package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"workdeck/internal/protocol"
)

// systemd may remove the runtime directory and forget the cgroup during stop.
// Save their verified identities before stopping so a reconnect can finish.
type cleanupResources struct {
	ControlGroup string
	LegacyDir    string
	PaneScopes   map[string]string
}

func (s *Sessions) cleanupPath(id string) string {
	return filepath.Join(s.dir, "terminal-cleanup", id+".json")
}

type unitState struct {
	load, active, group, description string
	parts, consists                  []string
}

func readUnitState(ctx context.Context, session protocol.Session) (unitState, error) {
	return readManagedUnit(ctx, session, unitName(session.ID)+".service")
}

func readManagedUnit(ctx context.Context, session protocol.Session, unit string) (unitState, error) {
	cmd, err := managerCommand(ctx, session, "systemctl", "show", "-p", "LoadState,ActiveState,ControlGroup,ConsistsOf,PartOf,Description", unit)
	if err != nil {
		return unitState{}, err
	}
	data, err := cmd.Output()
	state := unitState{}
	for _, line := range strings.Split(string(data), "\n") {
		key, value, _ := strings.Cut(line, "=")
		switch key {
		case "PartOf":
			state.parts = strings.Fields(value)
		case "ConsistsOf":
			state.consists = strings.Fields(value)
		case "Description":
			state.description = value
		case "LoadState":
			state.load = value
		case "ActiveState":
			state.active = value
		case "ControlGroup":
			state.group = value
		}
	}
	var exit *exec.ExitError
	if err != nil && !(state.load == "not-found" && errors.As(err, &exit) && exit.ExitCode() == 4) {
		return state, fmt.Errorf("查询终端 systemd 单元失败: %w", err)
	}
	if state.load == "" || state.active == "" {
		return state, errors.New("终端 systemd 单元状态不完整")
	}
	return state, nil
}

func validSessionGroup(group, id string) bool {
	return filepath.IsAbs(group) && filepath.Clean(group) == group && filepath.Base(group) == unitName(id)+".service"
}

func groupReleased(group string) (bool, error) {
	if group == "" {
		return true, nil
	}
	// Unified, hybrid, and legacy systemd hierarchies.
	for _, mount := range []string{"/sys/fs/cgroup", "/sys/fs/cgroup/unified", "/sys/fs/cgroup/systemd"} {
		if _, err := os.Stat(filepath.Join(mount, group)); err == nil {
			return false, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}
	return true, nil
}

func runUnitCommand(ctx context.Context, t protocol.Session, args ...string) error {
	cmd, err := managerCommand(ctx, t, "systemctl", args...)
	if err != nil {
		return err
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl %s: %w (%s)", args[0], err, strings.TrimSpace(string(out)))
	}
	return nil
}

var tmuxPaneScope = regexp.MustCompile(`^tmux-spawn-[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}\.scope$`)

// tmux builds with systemd support may place each pane in its own user
// scope. Newer builds advertise PartOf; older scopes identify the exact
// pane and server PIDs in their Description.
func (s *Sessions) paneScopes(ctx context.Context, t protocol.Session, service unitState, saved map[string]string) (map[string]string, error) {
	scopes := maps.Clone(saved)
	if scopes == nil {
		scopes = make(map[string]string)
	}
	parent := unitName(t.ID) + ".service"
	candidates := make(map[string]string)
	for _, name := range service.consists {
		if tmuxPaneScope.MatchString(name) {
			candidates[name] = ""
		}
	}
	if service.active == "active" {
		if data, err := s.tmuxRun(t.ID, "list-panes", "-a", "-F", "#{pid} #{pane_pid}"); err == nil {
			for _, line := range strings.Split(string(data), "\n") {
				pids := strings.Fields(line)
				if len(pids) != 2 {
					continue
				}
				server, e1 := strconv.Atoi(pids[0])
				pane, e2 := strconv.Atoi(pids[1])
				if e1 != nil || e2 != nil || server <= 0 || pane <= 0 {
					continue
				}
				groups, _ := os.ReadFile(filepath.Join("/proc", pids[1], "cgroup"))
				for _, group := range strings.Fields(string(groups)) {
					name := filepath.Base(group)
					if tmuxPaneScope.MatchString(name) {
						candidates[name] = fmt.Sprintf("tmux child pane %d launched by process %d", pane, server)
					}
				}
			}
		}
	}
	t.Scope = "user" // tmux starts these scopes on the user's systemd bus.
	for name, desc := range candidates {
		entry, err := readManagedUnit(ctx, t, name)
		if err != nil {
			return nil, err
		}
		if entry.load == "not-found" {
			continue
		}
		if !slices.Contains(entry.parts, parent) && (desc == "" || desc != entry.description) {
			return nil, errors.New("无法确认 tmux 窗格 scope 归属")
		}
		if entry.group != "" {
			scopes[name] = entry.group
		} else if _, ok := scopes[name]; !ok {
			scopes[name] = ""
		}
	}
	for name, group := range scopes {
		if !tmuxPaneScope.MatchString(name) || group != "" && (!filepath.IsAbs(group) || filepath.Clean(group) != group || filepath.Base(group) != name) {
			return nil, errors.New("无效的 tmux 窗格 scope")
		}
	}
	return scopes, nil
}

func (s *Sessions) stopForPurge(ctx context.Context, t protocol.Session) (cleanupResources, error) {
	var resources cleanupResources
	path := s.cleanupPath(t.ID)
	data, err := os.ReadFile(path)
	if err == nil {
		if err := json.Unmarshal(data, &resources); err != nil {
			return resources, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return resources, err
	}
	before := resources
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	state, err := readUnitState(ctx, t)
	if err != nil {
		return resources, err
	}
	if state.group != "" {
		resources.ControlGroup = state.group
	}
	if resources.ControlGroup != "" && !validSessionGroup(resources.ControlGroup, t.ID) {
		return resources, errors.New("终端 cgroup 路径无效")
	}
	resources.PaneScopes, err = s.paneScopes(ctx, t, state, resources.PaneScopes)
	if err != nil {
		return resources, err
	}
	if resources.LegacyDir == "" {
		if _, err := os.Stat(managedPath(s.dir, t.ID)); err == nil {
			resources.LegacyDir = legacyCodexRuntime(t.ID, resources.PaneScopes)
		} else if !errors.Is(err, os.ErrNotExist) {
			return resources, err
		}
	}
	if resources.LegacyDir != "" && !validLegacyRuntime(resources.LegacyDir) {
		return resources, errors.New("终端临时目录无效")
	}
	if resources.ControlGroup != before.ControlGroup || resources.LegacyDir != before.LegacyDir || !maps.Equal(resources.PaneScopes, before.PaneScopes) {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return resources, err
		}
		if err := atomicJSON(path, resources); err != nil {
			return resources, err
		}
	}
	service := unitName(t.ID) + ".service"
	owner := t
	owner.Scope = "user"
	// Start all stops before waiting. tmux-generated scopes may otherwise
	// keep a synchronous stop pending for the manager's default 90 seconds.
	for name := range resources.PaneScopes {
		if e := runUnitCommand(ctx, owner, "--no-block", "stop", name); e != nil {
			v, err := readManagedUnit(ctx, owner, name)
			if err != nil || v.load != "not-found" {
				return resources, e
			}
		}
	}
	if state.load != "not-found" {
		if e := runUnitCommand(ctx, t, "--no-block", "stop", service); e != nil {
			v, err := readUnitState(ctx, t)
			if err != nil || v.load != "not-found" && v.active != "failed" {
				return resources, e
			}
		}
	}
	killAfter := time.Now().Add(8 * time.Second)
	for {
		state, err = readUnitState(ctx, t)
		if err != nil {
			return resources, err
		}
		if state.active == "failed" {
			if err := runUnitCommand(ctx, t, "reset-failed", service); err != nil {
				if again, e := readUnitState(ctx, t); e != nil || again.load != "not-found" {
					return resources, err
				}
			}
		}
		released, err := groupReleased(resources.ControlGroup)
		if err != nil {
			return resources, err
		}
		done := released && state.load == "not-found"
		for name, group := range resources.PaneScopes {
			v, err := readManagedUnit(ctx, owner, name)
			if err != nil {
				return resources, err
			}
			gone, err := groupReleased(group)
			if err != nil {
				return resources, err
			}
			if v.load == "not-found" && gone {
				continue
			}
			done = false
			if v.active == "failed" {
				_ = runUnitCommand(ctx, owner, "reset-failed", name)
			}
			if time.Now().After(killAfter) && v.active == "deactivating" && v.group != "" && v.group == group {
				_ = runUnitCommand(ctx, owner, "kill", "-s", "KILL", name)
			}
		}
		if done {
			return resources, nil
		}
		select {
		case <-ctx.Done():
			return resources, fmt.Errorf("等待终端单元、窗格 scope 和 cgroup 释放: %w", ctx.Err())
		case <-time.After(180 * time.Millisecond):
		}
	}
}
