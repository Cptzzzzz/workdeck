package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"workdeck/internal/protocol"
)

func removeIfPresent(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (a *Agent) purgeTerminal(ctx context.Context, pool *fileWorkerPool, id string) (protocol.Session, error) {
	a.workspaceMutation.Lock()
	defer a.workspaceMutation.Unlock()
	if !validID(id) {
		return protocol.Session{}, errors.New("invalid terminal ID")
	}
	t, err := a.sessions.read(id)
	if errors.Is(err, os.ErrNotExist) {
		t = protocol.Session{ID: id}
	} else if err != nil {
		return t, err
	}
	if t.ID != id {
		return t, errors.New("会话记录标识不匹配")
	}
	resources, err := a.sessions.stopForPurge(ctx, t)
	if err != nil {
		return t, err
	}
	dir := a.sessions.dir
	owner, err := serviceUser()
	if t.RunUser != "" {
		owner, err = user.Lookup(t.RunUser)
	}
	if err != nil {
		return t, err
	}
	socketDir := filepath.Join("/run/user", owner.Uid, unitName(id))
	if t.Scope == "system" || t.Scope == "" && serviceScope() == "system" {
		socketDir = filepath.Join("/run", unitName(id))
	}
	legacyDir := resources.LegacyDir
	if _, err := os.Stat(managedPath(dir, id)); err == nil || legacyDir != "" {
		for _, path := range []string{socketDir, filepath.Join(dir, "codex-runtime", id), legacyDir} {
			if path != "" {
				if err := removeCodexDaemonSocket(owner.Uid, filepath.Join(path, "rpc.sock")); err != nil {
					return t, err
				}
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return t, err
	}
	if legacyDir != "" {
		// Remove only the two files created by the helper, as its original owner.
		for _, file := range []string{"rpc.sock", "backend.log"} {
			cmd, e := sessionCommand(ctx, t, "rm", "-f", "--", filepath.Join(legacyDir, file))
			if e != nil {
				return t, e
			}
			if e = cmd.Run(); e != nil {
				return t, e
			}
		}
		if e := os.Remove(legacyDir); e != nil && !errors.Is(e, os.ErrNotExist) {
			return t, e
		}
	}
	if err = pool.purgeWorkspaceResources(ctx, t); err != nil {
		return t, err
	}
	tmpDir := os.Getenv("TMUX_TMPDIR")
	if tmpDir == "" {
		tmpDir = "/tmp"
	}
	parent, err := os.OpenRoot(tmpDir)
	if err != nil {
		return t, err
	}
	defer parent.Close()
	name := "tmux-" + owner.Uid
	info, err := parent.Lstat(name)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return t, err
	}
	if err == nil && info.IsDir() && strconv.FormatUint(uint64(info.Sys().(*syscall.Stat_t).Uid), 10) == owner.Uid {
		socketInfo, statErr := parent.Lstat(filepath.Join(name, socketName(id)))
		if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			return t, statErr
		}
		if statErr == nil && socketInfo.Mode()&os.ModeSocket != 0 {
			if err := socketUnused(filepath.Join(tmpDir, name, socketName(id))); err != nil {
				return t, err
			}
			// Run the unlink as the actual owner, including for migrated sessions.
			cmd, err := sessionCommand(ctx, t, "rm", "-f", "--", filepath.Join(tmpDir, name, socketName(id)))
			if err != nil {
				return t, err
			}
			if err = cmd.Run(); err != nil {
				return t, err
			}
		}
	}
	a.noticeMu.Lock()
	defer a.noticeMu.Unlock()
	if err = os.RemoveAll(filepath.Join(dir, "codex-runtime", id)); err != nil {
		return t, err
	}
	for _, path := range []string{managedPath(dir, id), codexEventPath(dir, id), filepath.Join(dir, "codex-notification-baselines", id+".json")} {
		if err = removeIfPresent(path); err != nil {
			return t, err
		}
	}
	items, err := os.ReadDir(noticeDir(dir))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return t, err
	}
	for _, item := range items {
		path := filepath.Join(noticeDir(dir), item.Name())
		var n codexNotice
		b, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return t, err
		}
		if json.Unmarshal(b, &n) == nil && n.TerminalID == id {
			if err = removeIfPresent(path); err != nil {
				return t, err
			}
		}
	}
	a.goalMu.Lock()
	delete(a.goalResolutions, id)
	a.goalMu.Unlock()
	a.controlMu.Lock()
	delete(a.controllers, id)
	a.controlMu.Unlock()
	if err := removeIfPresent(a.sessions.cleanupPath(id)); err != nil {
		return t, err
	}
	a.sessions.mu.Lock()
	defer a.sessions.mu.Unlock()
	if err := removeIfPresent(a.sessions.path(id)); err != nil {
		return t, err
	}
	t.State, t.Error = "closed", ""
	return t, nil
}

// Older helpers create a randomly named runtime directory. Bind it to this
// terminal through the live backend's stderr and systemd cgroup before stopping
// the unit.
func legacyCodexRuntime(id string, scopes map[string]string) string {
	procs, _ := os.ReadDir("/proc")
	suffix := "/" + unitName(id) + ".service"
	for _, proc := range procs {
		if _, err := strconv.Atoi(proc.Name()); err != nil {
			continue
		}
		base := filepath.Join("/proc", proc.Name())
		target, err := os.Readlink(filepath.Join(base, "fd", "2"))
		if err != nil || filepath.Base(target) != "backend.log" {
			continue
		}
		dir := filepath.Dir(target)
		if !validLegacyRuntime(dir) {
			continue
		}
		groups, err := os.ReadFile(filepath.Join(base, "cgroup"))
		if err != nil {
			continue
		}
		for _, group := range strings.Split(string(groups), "\n") {
			_, pane := scopes[filepath.Base(group)]
			if strings.HasSuffix(group, suffix) || pane {
				return dir
			}
		}
	}
	return ""
}

func validLegacyRuntime(dir string) bool {
	if filepath.Dir(dir) != os.TempDir() {
		return false
	}
	number, ok := strings.CutPrefix(filepath.Base(dir), "workdeck-codex-")
	if !ok {
		return false
	}
	_, err := strconv.ParseUint(number, 10, 32)
	return err == nil
}

func socketUnused(path string) error {
	conn, err := net.DialTimeout("unix", path, 250*time.Millisecond)
	if err == nil {
		conn.Close()
		return errors.New("终端套接字仍在监听")
	}
	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// Codex can redirect an explicit --listen address into its per-user daemon
// directory under SHA256(address). Compute only this terminal's exact name.
// Never follow rpc.sock or enumerate/delete other Codex endpoints.
func removeCodexDaemonSocket(uid, address string) error {
	base := filepath.Join("/tmp", "codex-daemon-"+uid)
	name := fmt.Sprintf("%x", sha256.Sum256([]byte(address)))
	info, err := os.Lstat(base)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 || strconv.FormatUint(uint64(info.Sys().(*syscall.Stat_t).Uid), 10) != uid {
		return errors.New("Codex 套接字目录的所有者或权限异常")
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return err
	}
	defer root.Close()
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		return errors.New("Codex 套接字目录已更改")
	}
	var lock *os.File
	lockInfo, err := root.Lstat(name + ".lock")
	if err == nil {
		if !lockInfo.Mode().IsRegular() {
			return errors.New("Codex 套接字锁类型异常")
		}
		lock, err = root.OpenFile(name+".lock", os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return err
		}
		defer lock.Close()
		if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	socket, err := root.Lstat(name)
	if err == nil {
		if socket.Mode()&os.ModeSocket == 0 {
			return errors.New("Codex 套接字类型异常")
		}
		if err := socketUnused(filepath.Join(base, name)); err != nil {
			return err
		}
		if err := root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if lock != nil {
		if err := root.Remove(name + ".lock"); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}
