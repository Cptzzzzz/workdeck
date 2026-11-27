package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
	"workdeck/internal/protocol"
)

func TestConversationPaginatesLongMessagesWithoutToolOrOtherTurnOutput(t *testing.T) {
	const thread = "11111111-1111-4111-8111-111111111111"
	long := strings.Repeat("转", 54000)
	call := func(method string, params, result any) error {
		p := params.(map[string]any)
		if method != "thread/items/list" || p["threadId"] != thread || p["turnId"] != "round" || p["sortDirection"] != "asc" || p["deferOutput"] == nil {
			t.Fatal("incorrect Codex query", method)
		}
		item := func(turn, kind, text string) map[string]any {
			return map[string]any{"turnId": turn, "item": map[string]any{"type": kind, "text": text}}
		}
		rows := []any{item("round", "reasoning", "private"), item("another", "agentMessage", "different turn"), item("round", "commandExecution", "hidden"), item("round", "agentMessage", long), item("round", "plan", "后续")}
		b, _ := json.Marshal(map[string]any{"data": rows})
		return json.Unmarshal(b, result)
	}
	var all strings.Builder
	q := protocol.CodexConversationQuery{Thread: thread, Turn: "round"}
	for n := 0; n < 5; n++ {
		page := &protocol.CodexConversationPage{Thread: thread}
		if err := conversationItems(call, page, q); err != nil {
			t.Fatal(err)
		}
		size := 0
		for _, item := range page.Items {
			if !utf8.ValidString(item.Text) || item.Role != "plan" && item.Continued != (n > 0) {
				t.Fatal("bad message continuity")
			}
			all.WriteString(item.Text)
			size += len(item.Text)
		}
		if size > 64<<10 {
			t.Fatal("page too large")
		}
		if page.Cursor == "" {
			break
		}
		if page.Cursor == q.Cursor {
			t.Fatal("stalled cursor")
		}
		q.Cursor = page.Cursor
	}
	if all.String() != long+"后续" {
		t.Fatal("history was lost, duplicated, or included a non-visible item")
	}
}

func verifyConversationFromInstalledCodex(t *testing.T, ctx context.Context, thread, profile, cwd string) {
	t.Helper()
	s := &Sessions{dir: t.TempDir()}
	var nonce [24]byte
	rand.Read(nonce[:])
	id := hex.EncodeToString(nonce[:])
	for _, dir := range []string{"sessions", "codex-events"} {
		if err := os.MkdirAll(filepath.Join(s.dir, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := atomicJSON(s.path(id), protocol.Session{ID: id, State: "running"}); err != nil {
		t.Fatal(err)
	}
	if err := atomicJSON(codexEventPath(s.dir, id), protocol.CodexObservation{ThreadID: thread}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.conversation(ctx, id, &protocol.CodexConversationQuery{Thread: "aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa"}); err == nil {
		t.Fatal("accepted a different thread")
	}
	matches, err := s.conversation(ctx, id, &protocol.CodexConversationQuery{Search: "SHARED-ORIGIN"})
	if err != nil || len(matches.Turns) != 1 || !strings.Contains(matches.Turns[0].Prompt, "shared-origin-marker") {
		t.Fatalf("installed CLI historical turn lookup: %v, %+v", err, matches)
	}
	result, err := s.conversation(ctx, id, &protocol.CodexConversationQuery{Thread: thread, Turn: matches.Turns[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	var prompt, reply bool
	for _, item := range result.Items {
		prompt = prompt || item.Role == "user" && strings.Contains(item.Text, "shared-origin-marker")
		reply = reply || item.Role == "assistant" && strings.Contains(item.Text, "sample reply")
	}
	if !prompt || !reply {
		t.Fatal("historical user/assistant messages missing from real Codex fixture")
	}
	t.Run("native viewport", func(t *testing.T) {
		verifyNativeViewport(t, ctx, s, id, protocol.CodexJump{Thread: thread, Turn: matches.Turns[0].ID}, profile, cwd)
	})
}

func TestConversationNavigationInTmux(t *testing.T) {
	tmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux unavailable")
	}
	cat, err := exec.LookPath("cat")
	if err != nil {
		t.Skip("cat unavailable")
	}
	for _, name := range []string{"codex", "reader"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			id := "history-" + rand.Text()
			s := &Sessions{dir: dir, tmux: tmux}
			mock := filepath.Join(dir, name)
			out := filepath.Join(dir, "received")
			if err := os.Symlink(cat, mock); err != nil {
				t.Fatal(err)
			}
			// An isolated foreground process records the exact terminal bytes.
			command := "stty raw -echo && printf '\\033[?1049h' && exec " + shellQuote(mock) + " >" + shellQuote(out)
			if b, err := s.tmuxRun(id, "-f", "/dev/null", "new-session", "-d", "-s", "main", command); err != nil {
				t.Fatalf("tmux fixture: %v %s", err, b)
			}
			t.Cleanup(func() { _, _ = s.tmuxRun(id, "kill-server") })
			deadline := time.Now().Add(3 * time.Second)
			for {
				b, _ := s.tmuxRun(id, "display-message", "-p", "-t", "main:0.0", "#{alternate_on}:#{pane_current_command}")
				if strings.TrimSpace(string(b)) == "1:"+name {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("foreground fixture didn't start: %s", b)
				}
				time.Sleep(15 * time.Millisecond)
			}
			s.navigateCodex(id, true)
			s.navigateCodex(id, false)
			// A distinct byte also fences both earlier tmux sends.
			if _, err := s.tmuxRun(id, "send-keys", "-t", "main:0.0", "-l", "!"); err != nil {
				t.Fatal(err)
			}
			for {
				b, _ := os.ReadFile(out)
				if strings.HasSuffix(string(b), "!") {
					if name == "reader" && string(b) != "!" {
						t.Fatal("unrelated foreground program received navigation keys")
					}
					if name == "codex" && string(b) != "\x1bOR\x1b[1;5F!" {
						t.Fatalf("unexpected F3 / Ctrl-End sequence %q", b)
					}
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("fixture did not receive input")
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}
