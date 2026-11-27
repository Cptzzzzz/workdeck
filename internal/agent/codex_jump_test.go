package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"workdeck/internal/protocol"
)

func TestNativeJumpUsesTheSelectedOccurrenceAcrossPages(t *testing.T) {
	user := func(text string) conversationItem {
		raw, _ := json.Marshal(map[string]any{"type": "userMessage", "content": []any{map[string]string{"type": "text", "text": text}}})
		var item conversationItem
		if err := json.Unmarshal(raw, &item); err != nil {
			t.Fatal(err)
		}
		return item
	}
	const thread = "11111111-1111-4111-8111-111111111111"
	pages := map[string]turnSummaries{
		"": {Data: []conversationTurn{
			{ID: "recent", Items: []conversationItem{user("继续完成"), {Type: "agentMessage", Text: "继续"}, {Type: "commandExecution", Text: "继续"}}},
			{ID: "different", Items: []conversationItem{user("请继续")}},
		}, Next: "older"},
		"older": {Data: []conversationTurn{
			{ID: "repeat", Items: []conversationItem{user("继续")}},
			{ID: "target", Items: []conversationItem{user("继续\n第二行"), user("继续\x1b[Atest")}},
			{ID: "earliest", Items: []conversationItem{user("继续")}},
		}},
	}
	call := func(method string, params, result any) error {
		p := params.(map[string]any)
		if method != "thread/turns/list" || p["threadId"] != thread || p["sortDirection"] != "desc" || p["itemsView"] != "summary" {
			t.Fatal("unexpected query", method, p)
		}
		cursor, _ := p["cursor"].(string)
		*result.(*turnSummaries) = pages[cursor]
		return nil
	}
	target := protocol.CodexJump{Thread: thread, Turn: "target"}
	anchor, err := resolveJumpAnchor(context.Background(), call, target, 32)
	if err != nil || anchor != (jumpAnchor{text: "继续", newer: 3}) {
		t.Fatalf("wrong occurrence: %+v %v", anchor, err)
	}
	if got := jumpPrompt(user("💡中文ABC"), 3); got != "💡中文" {
		t.Fatal(got)
	}
	target.Turn = "missing"
	if _, err = resolveJumpAnchor(context.Background(), call, target, 32); err == nil {
		t.Fatal("accepted missing turn")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = resolveJumpAnchor(ctx, call, target, 32); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestNativeJumpRecognizesOnlyUserSearchHitsAndTheLiveFindCaret(t *testing.T) {
	for _, ex := range []struct {
		row string
		hit bool
	}{
		{"› \x1b[7;38;2;0;7;27m继续\x1b[0m工作", true},
		{"› \x1b[38;5;7m继续\x1b[0m", false},
		{"› \x1b[7;38:2::0:7:27m继续\x1b[27m", true},
		{"› 请\x1b[7m继续\x1b[0m", false},
		{"  └ \x1b[7m继续\x1b[0m", false},
		{"    › \x1b[7m继续\x1b[0m", false},
		{"• \x1b[7m继续\x1b[0m", false},
		{"› 继续", false},
	} {
		raw := strings.Join([]string{ex.row, "", "  Find: 继续", "  enter accept · ^p older · ^n newer · esc cancel", "WDJ %2/100/codex/11/2/0/90/1/1", ""}, "\n")
		screen, err := parseNativeScreen(raw)
		if err != nil {
			t.Fatal(err)
		}
		q, _, ok := screen.searchField()
		if !ok || q != "继续" || screen.userHit(q) != ex.hit {
			t.Errorf("screen did not distinguish user hit %q", ex.row)
		}
		screen.y--
		if _, _, ok := screen.searchField(); ok {
			t.Fatal("accepted a Find field away from the cursor")
		}
		screen.y++
		screen.inMode = true
		if _, _, ok := screen.searchField(); ok {
			t.Fatal("accepted a copy-mode screenshot")
		}
	}
	s := nativeScreen{command: "codex-foo,bar", alternate: true}
	if s.codexForeground() {
		t.Fatal("accepted unsafe tmux command name")
	}
}

// Reuse the local model and real two-turn thread set up by the profile test.
// A dedicated Unix socket and tmux server keep the test independent of any
// already-running CLI or user session.
func verifyNativeViewport(t *testing.T, ctx context.Context, s *Sessions, id string, target protocol.CodexJump, profile, cwd string) {
	t.Helper()
	tmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux unavailable")
	}
	s.tmux = tmux
	t.Setenv("CODEX_SQLITE_HOME", os.Getenv("CODEX_HOME"))
	t.Setenv("CODEX_HOME", profile)
	t.Setenv("TERM", "xterm-256color")
	socketDir, err := os.MkdirTemp("", "wd-jump-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(socketDir) })
	socketPath := filepath.Join(socketDir, "rpc.sock")
	endpoint := "unix://" + socketPath
	backend := exec.CommandContext(ctx, "codex", "app-server", "--listen", endpoint)
	backend.Dir = cwd
	if err = backend.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Process.Kill(); _ = backend.Wait() })
	deadline := time.Now().Add(12 * time.Second)
	for {
		if _, err = os.Stat(socketPath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("fixture Codex app-server did not listen")
		}
		time.Sleep(30 * time.Millisecond)
	}
	out, err := s.tmuxRun(id, "-f", "/dev/null", "new-session", "-d", "-s", "main", "-x", "92", "-y", "20", "-c", cwd, "codex", "--remote", endpoint, "--cd", cwd, "resume", target.Thread)
	if err != nil {
		t.Fatalf("start fixture TUI: %v %s", err, out)
	}
	t.Cleanup(func() { _, _ = s.tmuxRun(id, "kill-server") })
	pane := nativeJumpPane{sessions: s, id: id, guard: func(f func() error) error { return f() }}
	until := func(want func(nativeScreen) bool) {
		t.Helper()
		for {
			sc, e := pane.screen(ctx)
			if e == nil && want(sc) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("fixture native viewport did not reach expected state", e, sc.lines)
			}
			time.Sleep(30 * time.Millisecond)
		}
	}
	until(func(sc nativeScreen) bool {
		return strings.Contains(jumpSGR.ReplaceAllString(strings.Join(sc.lines, "\n"), ""), "second-profile-marker")
	})
	if err = pane.keys(ctx, "-l", "test-draft"); err != nil {
		t.Fatal(err)
	}
	searchCtx, stop := context.WithDeadline(ctx, deadline)
	defer stop()
	if err = s.jumpCodex(searchCtx, id, "33333333-3333-4333-8333-333333333333", &target, pane.guard); err != nil {
		t.Fatal(err)
	}
	until(func(sc nativeScreen) bool {
		q, _, ok := sc.searchField()
		return ok && q == "shared-origin-marker" && sc.userHit(q) && strings.Contains(strings.Join(sc.lines, "\n"), "sample reply")
	})
	s.navigateCodex(id, false)
	until(func(sc nativeScreen) bool {
		_, _, find := sc.searchField()
		plain := jumpSGR.ReplaceAllString(strings.Join(sc.lines, "\n"), "")
		return !find && strings.Contains(plain, "second-profile-marker") && strings.Contains(plain, "test-draft")
	})
}
