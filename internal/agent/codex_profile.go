package agent

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"workdeck/internal/protocol"
)

func profileDir(data, id string) (string, error) {
	if !protocol.ValidCodexAccount(id) {
		return "", errors.New("无效的 Codex 账号")
	}
	return filepath.Join(data, "codex-accounts", "profiles", id), nil
}

// Codex stores renewable credentials relative to CODEX_HOME. Point the profile at
// the node user's existing history directories and SQLite home, including writer
// locks, so native /resume and Workdeck continue to use the same thread IDs.
func prepareProfile(data, id string) (string, error) {
	dir, err := profileDir(data, id)
	if err != nil {
		return "", err
	}
	base, err := codexHome()
	if err != nil {
		return "", err
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	for _, name := range []string{"sessions", "archived_sessions", "thread-writer-locks", "session_index.jsonl", "session_index.jsonl.lock", "config.toml", "hooks.json", "AGENTS.md", "skills", "rules", "plugins"} {
		target := filepath.Join(base, name)
		if name == "sessions" || name == "archived_sessions" || name == "thread-writer-locks" || name == "skills" || name == "rules" || name == "plugins" {
			if err = os.MkdirAll(target, 0700); err != nil {
				return "", err
			}
		}
		link := filepath.Join(dir, name)
		if err = os.Symlink(target, link); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	return dir, nil
}

func profileEnv(base []string, home string, shareHistory bool) ([]string, error) {
	env := make([]string, 0, len(base)+2)
	for _, e := range base {
		key, _, _ := strings.Cut(e, "=")
		switch key {
		case "CODEX_HOME", "OPENAI_API_KEY", "CODEX_API_KEY", "CODEX_ACCESS_TOKEN":
			continue
		case "CODEX_SQLITE_HOME":
			if !shareHistory {
				continue
			}
		}
		env = append(env, e)
	}
	env = append(env, "CODEX_HOME="+home)
	if shareHistory && os.Getenv("CODEX_SQLITE_HOME") == "" {
		common, err := codexHome()
		if err != nil {
			return nil, err
		}
		env = append(env, "CODEX_SQLITE_HOME="+common)
	}
	return env, nil
}

func checkedProfile(data, id string) (string, error) {
	dir, err := profileDir(data, id)
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(filepath.Join(dir, "auth.json"))
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return "", errors.New("该账号尚未在此节点授权，请重新使用设备码登录")
	}
	return dir, nil
}

func profileArgs() []string {
	return []string{"-c", `cli_auth_credentials_store="file"`, "-c", `model_provider="openai"`}
}
