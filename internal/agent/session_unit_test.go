package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"workdeck/internal/files"
	"workdeck/internal/protocol"
)

// Opt in on a Linux host with a running systemd manager and tmux.
// Only units created by this test are stopped.
func TestPurgeReleasesDetachedProcessAndUnit(t *testing.T) {
	if os.Getenv("WORKDECK_TEST_SYSTEMD") != "1" {
		t.Skip("requires a live systemd manager")
	}
	dir := t.TempDir()
	s, err := newSessions(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := &Agent{sessions: s, identity: Identity{NodeID: files.NewID(time.Now())}}
	pool := newFileWorkerPool(a)
	t.Cleanup(pool.Close)
	state := filepath.Join(dir, "worker-state")
	pool.statePath = func(*user.User, string) string { return state }
	create := func() protocol.Session {
		t.Helper()
		id := files.NewID(time.Now())
		session, err := s.Create(protocol.Session{ID: id, Cwd: dir})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, err := a.purgeTerminal(context.Background(), pool, id); err != nil {
				t.Error(err)
			}
		})
		return session
	}
	keep, doomed := create(), create()
	u, err := readUnitState(context.Background(), doomed)
	if err != nil || !validSessionGroup(u.group, doomed.ID) {
		t.Fatal(u, err)
	}
	// A detached job that ignores HUP and TERM exercises systemd's final kill.
	pidFile := filepath.Join(dir, "detached-pid")
	command := "setsid sh -c " + shellQuote("trap '' HUP TERM; echo $$ > "+shellQuote(pidFile)+"; exec sleep 300") + " </dev/null >/dev/null 2>&1 &"
	if out, err := s.tmuxRun(doomed.ID, "send-keys", "-t", "main", "-l", command); err != nil {
		t.Fatal(err, string(out))
	}
	if out, err := s.tmuxRun(doomed.ID, "send-keys", "-t", "main", "Enter"); err != nil {
		t.Fatal(err, string(out))
	}
	var pid int
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		data, _ := os.ReadFile(pidFile)
		pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		if pid > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatal("detached job did not start")
	}
	proc := fmt.Sprintf("/proc/%d", pid)
	group, err := os.ReadFile(filepath.Join(proc, "cgroup"))
	if err != nil {
		t.Fatal(err)
	}
	paneGroup := ""
	if !strings.Contains(string(group), u.group) {
		scopes, err := s.paneScopes(context.Background(), doomed, u, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, candidate := range scopes {
			if candidate != "" && strings.Contains(string(group), candidate) {
				paneGroup = candidate
				break
			}
		}
		if paneGroup == "" {
			t.Fatal("job outside the terminal unit and its owned pane scopes")
		}
	}
	if _, err = a.purgeTerminal(context.Background(), pool, doomed.ID); err != nil {
		t.Fatal(err)
	}
	end, err := readUnitState(context.Background(), doomed)
	if err != nil || end.load != "not-found" {
		t.Fatal(end, err)
	}
	released, err := groupReleased(u.group)
	if err != nil || !released {
		t.Fatal("cgroup still present", err)
	}
	if paneGroup != "" {
		gone, err := groupReleased(paneGroup)
		owner := doomed
		owner.Scope = "user"
		paneUnit, e := readManagedUnit(context.Background(), owner, filepath.Base(paneGroup))
		if !gone || err != nil || e != nil || paneUnit.load != "not-found" {
			t.Fatal("pane scope remains", err, e)
		}
	}
	for _, path := range []string{proc, s.path(doomed.ID), s.cleanupPath(doomed.ID), state} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("resource remains", path, err)
		}
	}
	if after := s.inspect(keep); after.State != "running" || after.PanePID != keep.PanePID {
		t.Fatal("other terminal changed", after)
	}
}

func TestPurgeOnlyRetiresLastWorkspaceWorker(t *testing.T) {
	a, id := testAgent(t, "")
	pool := newFileWorkerPool(a)
	defer pool.Close()
	state := filepath.Join(t.TempDir(), "worker")
	pool.statePath = func(*user.User, string) string { return state }
	pool.selfBinary = testWorkerBinary(t)
	ctx := context.Background()
	session := protocol.Session{ID: id}
	if err := pool.purgeWorkspaceResources(ctx, session); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(state); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("purge created a worker database")
	}
	worker, err := pool.forTerminal(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	other := files.NewID(time.Now())
	for _, terminal := range []string{id, other} {
		spec := files.Workspace{ID: files.NewID(time.Now()), TerminalID: terminal, Root: t.TempDir(), Revision: 1}
		if err := worker.Call(ctx, "workspace.register", "", 0, spec, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := pool.purgeWorkspaceResources(ctx, session); err != nil || !worker.alive() {
		t.Fatal("shared worker interrupted", err)
	}
	if err := pool.purgeWorkspaceResources(ctx, protocol.Session{ID: other}); err != nil || worker.alive() {
		t.Fatal("idle worker not released", err)
	}
	// After Agent restart the stored database must still be checked on replay.
	if err := pool.purgeWorkspaceResources(ctx, session); err != nil || len(pool.workers) != 0 {
		t.Fatal("replay left a worker running", err)
	}
}
