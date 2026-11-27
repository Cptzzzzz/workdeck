package agent

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"workdeck/internal/protocol"
)

type jumpAnchor struct {
	text  string
	newer int
}

// Find starts at the newest matching text. Count only user-message starts so
// quoted prompts in replies or tool output do not shift repeated questions.
func resolveJumpAnchor(ctx context.Context, call historyCall, target protocol.CodexJump, maxRunes int) (jumpAnchor, error) {
	newer := map[string]int{}
	seen := map[string]bool{}
	cursor := ""
	for !seen[cursor] {
		if err := ctx.Err(); err != nil {
			return jumpAnchor{}, err
		}
		seen[cursor] = true
		page, err := listTurnSummaries(call, target.Thread, cursor, 40)
		if err != nil {
			return jumpAnchor{}, err
		}
		for _, turn := range page.Data {
			var prompts []string
			for _, item := range turn.Items {
				if text := jumpPrompt(item, maxRunes); text != "" {
					prompts = append(prompts, text)
				}
			}
			for i := len(prompts) - 1; i >= 0; i-- {
				folded := strings.ToLower(prompts[i])
				if turn.ID == target.Turn && i == 0 {
					result := jumpAnchor{text: prompts[i]}
					for prefix, n := range newer {
						if strings.HasPrefix(prefix, folded) {
							result.newer += n
						}
					}
					return result, nil
				}
				newer[folded]++
			}
			if turn.ID == target.Turn {
				return jumpAnchor{}, errors.New("这一轮没有可定位的文字提问，可使用原生查找")
			}
		}
		if page.Next == "" {
			break
		}
		cursor = page.Next
	}
	return jumpAnchor{}, errors.New("当前对话中没有找到所选轮次，请重新打开提问列表")
}

func jumpPrompt(item conversationItem, limit int) string {
	if item.Type != "userMessage" {
		return ""
	}
	for _, part := range item.Content {
		if part.Type != "text" {
			continue
		}
		text := strings.TrimSpace(part.Text)
		// A single printable literal, never a terminal control sequence.
		var prefix []rune
		for _, r := range text {
			if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' || len(prefix) >= limit {
				break
			}
			prefix = append(prefix, r)
		}
		if s := strings.TrimSpace(string(prefix)); s != "" {
			return s
		}
	}
	return ""
}

const jumpTargetPane = "main:0.0"
const jumpPaneFormat = "WDJ #{pane_id}/#{pane_pid}/#{pane_current_command}/#{cursor_x}/#{cursor_y}/#{pane_in_mode}/#{pane_width}/#{alternate_on}/#{cursor_flag}"

var jumpSGR = regexp.MustCompile(`\x1b\[([0-9:;]*)m`)
var jumpPaneID = regexp.MustCompile(`^%[0-9]+$`)
var codexExecutable = regexp.MustCompile(`^codex(-[A-Za-z0-9_.-]+)?$`)

type nativeScreen struct {
	lines                    []string
	pane, command            string
	pid, x, y, width         int
	inMode, alternate, caret bool
}

func parseNativeScreen(raw string) (nativeScreen, error) {
	lines := strings.Split(strings.TrimSuffix(raw, "\n"), "\n")
	metadata, ok := strings.CutPrefix(lines[len(lines)-1], "WDJ ")
	fields := strings.Split(metadata, "/")
	var s nativeScreen
	if !ok || len(fields) != 9 {
		return s, errors.New("无法读取原生终端的显示状态")
	}
	s.lines = lines[:len(lines)-1]
	s.pane, s.command = fields[0], fields[2]
	s.pid, _ = strconv.Atoi(fields[1])
	s.x, _ = strconv.Atoi(fields[3])
	s.y, _ = strconv.Atoi(fields[4])
	s.width, _ = strconv.Atoi(fields[6])
	s.inMode = fields[5] != "0"
	s.alternate = fields[7] == "1"
	s.caret = fields[8] == "1"
	if !jumpPaneID.MatchString(s.pane) || s.pid <= 0 || s.width < 1 || s.y < 0 || s.y >= len(s.lines) {
		return s, errors.New("原生终端尺寸已变化，请重试")
	}
	return s, nil
}

func (s nativeScreen) codexForeground() bool {
	return codexExecutable.MatchString(s.command) || s.alternate && (s.command == "workdeck" || s.command == "node")
}

func (s nativeScreen) searchField() (query, status string, ok bool) {
	if !s.caret || s.inMode || s.y+1 >= len(s.lines) {
		return
	}
	line := strings.TrimSpace(jumpSGR.ReplaceAllString(s.lines[s.y], ""))
	query, ok = strings.CutPrefix(line, "Find:")
	if !ok {
		return
	}
	status = strings.ToLower(strings.TrimSpace(jumpSGR.ReplaceAllString(s.lines[s.y+1], "")))
	// A prompt or quoted "Find:" in the transcript cannot claim the real caret
	// and the native Find footer below it.
	ok = strings.Contains(status, "esc") && (strings.Contains(status, "cancel") || strings.Contains(status, "find") || strings.Contains(status, "accept") || strings.Contains(status, "matches") || strings.Contains(status, "loading"))
	return strings.TrimSpace(query), status, ok
}

// tmux -e preserves Codex's reverse-video highlight. Only a highlight at
// the start of a native user cell counts, never the sticky heading or editor.
func (s nativeScreen) userHit(query string) bool {
	inverse := false
	for _, row := range s.lines[:s.y] {
		var plain strings.Builder
		first := -1
		add := func(text string) {
			if text != "" && inverse && first < 0 {
				first = plain.Len()
			}
			plain.WriteString(text)
		}
		offset := 0
		for _, m := range jumpSGR.FindAllStringSubmatchIndex(row, -1) {
			add(row[offset:m[0]])
			codes := strings.Split(row[m[2]:m[3]], ";")
			for i := 0; i < len(codes); i++ {
				switch codes[i] {
				case "", "0", "27":
					inverse = false
				case "7":
					inverse = true
				case "38", "48", "58":
					// A palette index or RGB component can itself be 0, 7 or 27.
					if i+1 < len(codes) {
						switch codes[i+1] {
						case "5":
							i += 2
						case "2":
							i += 4
						}
					}
				}
			}
			offset = m[1]
		}
		add(row[offset:])
		text := plain.String()
		if first >= 0 && strings.TrimRight(text[:first], " ") == "›" && strings.HasPrefix(strings.ToLower(text[first:]), strings.ToLower(query)) {
			return true
		}
	}
	return false
}

type nativeJumpPane struct {
	sessions *Sessions
	session  protocol.Session
	id       string
	guard    func(func() error) error
}

func (p nativeJumpPane) tmux(ctx context.Context, input string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	command, err := sessionCommand(ctx, p.session, p.sessions.tmux, append([]string{"-L", socketName(p.id)}, args...)...)
	if err != nil {
		return "", err
	}
	if input != "" {
		command.Stdin = strings.NewReader(input)
	}
	out, err := command.Output()
	if err != nil {
		return "", errors.New("无法访问当前 tmux 窗格")
	}
	return string(out), nil
}

func (p nativeJumpPane) screen(ctx context.Context) (nativeScreen, error) {
	raw, err := p.tmux(ctx, "", "capture-pane", "-p", "-e", "-t", jumpTargetPane, ";", "display-message", "-p", "-t", jumpTargetPane, jumpPaneFormat)
	if err != nil {
		return nativeScreen{}, err
	}
	return parseNativeScreen(raw)
}
func (p nativeJumpPane) action(ctx context.Context, input string, args ...string) error {
	return p.guard(func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		_, err := p.tmux(ctx, input, args...)
		return err
	})
}
func (p nativeJumpPane) keys(ctx context.Context, keys ...string) error {
	return p.action(ctx, "", append([]string{"send-keys", "-t", jumpTargetPane}, keys...)...)
}
func (p nativeJumpPane) wait(ctx context.Context, initial nativeScreen, check func(nativeScreen) (bool, error)) (nativeScreen, error) {
	tick := time.NewTicker(35 * time.Millisecond)
	defer tick.Stop()
	for {
		s, err := p.screen(ctx)
		if err != nil {
			return s, err
		}
		if s.pane != initial.pane || s.pid != initial.pid || !s.codexForeground() || s.inMode {
			return s, errors.New("终端前台已改变，已停止定位")
		}
		if done, err := check(s); done || err != nil {
			return s, err
		}
		select {
		case <-ctx.Done():
			return s, ctx.Err()
		case <-tick.C:
		}
	}
}

func (p nativeJumpPane) pasteFind(ctx context.Context, screen nativeScreen, text, request string) error {
	// Feed a named tmux buffer over stdin. No clipboard, argv prompt, newline
	// or Enter. tmux rechecks the exact pane and Find caret before pasting.
	name := "wd-find-" + request
	guard := fmt.Sprintf("#{==:#{pane_id}/#{pane_pid}/#{pane_current_command}/#{cursor_x}/#{cursor_y}/#{pane_in_mode},%s/%d/%s/%d/%d/0}", screen.pane, screen.pid, screen.command, screen.x, screen.y)
	paste := "paste-buffer -p -d -b " + name + " -t " + jumpTargetPane
	remove := "delete-buffer -b " + name
	err := p.action(ctx, text, "load-buffer", "-b", name, "-", ";", "if-shell", "-F", "-t", jumpTargetPane, guard, paste, remove)
	if err != nil {
		_, _ = p.tmux(context.Background(), "", "delete-buffer", "-b", name)
	}
	return err
}

func (s *Sessions) jumpCodex(ctx context.Context, id, request string, target *protocol.CodexJump, guard func(func() error) error) error {
	if !validID(id) || !protocol.ValidThreadID(request) || !target.Valid() {
		return errors.New("对话定位参数无效")
	}
	record, thread, err := s.boundConversation(id, target.Thread)
	if err != nil {
		return err
	}
	p := nativeJumpPane{s, record, id, guard}
	start, err := p.screen(ctx)
	if err != nil {
		return err
	}
	if !start.codexForeground() || !codexProcesses().hasCodex(start.pid) {
		return errors.New("前台当前未运行 Codex")
	}
	if start.width < 24 {
		return errors.New("请先加宽终端，再定位提问")
	}
	var anchor jumpAnchor
	err = withHistoryCall(ctx, record, "", func(call historyCall) error {
		var e error
		anchor, e = resolveJumpAnchor(ctx, call, *target, min(32, (start.width-12)/2))
		return e
	})
	if err != nil {
		return err
	}
	if _, _, err = s.boundConversation(id, thread); err != nil {
		return err
	}
	fresh, err := p.screen(ctx)
	if err != nil {
		return err
	}
	if fresh.pane != start.pane || fresh.pid != start.pid || !fresh.codexForeground() {
		return errors.New("终端前台已改变")
	}
	if fresh.inMode {
		if err = p.action(ctx, "", "send-keys", "-X", "-t", jumpTargetPane, "cancel"); err != nil {
			return err
		}
	}
	if err = p.keys(ctx, "C-End", "F3"); err != nil {
		return err
	}
	openCtx, stop := context.WithTimeout(ctx, 2500*time.Millisecond)
	empty, err := p.wait(openCtx, start, func(screen nativeScreen) (bool, error) { q, _, ok := screen.searchField(); return ok && q == "", nil })
	stop()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("Codex 未打开原生查找，请先关闭当前弹窗并确认 F3 绑定")
	}
	if err = p.pasteFind(ctx, empty, anchor.text, request); err != nil {
		return err
	}
	// A resized pane or lost Find focus can make the guarded paste a no-op.
	// Report that immediately instead of spending the history scan timeout.
	pasteCtx, stopPaste := context.WithTimeout(ctx, 2500*time.Millisecond)
	_, err = p.wait(pasteCtx, start, func(screen nativeScreen) (bool, error) {
		q, _, ok := screen.searchField()
		return ok && q == anchor.text, nil
	})
	stopPaste()
	if err != nil {
		return errors.New("原生查找框已变化，请重新选择提问")
	}
	previousX := -1
	for {
		var missingSince time.Time
		stableX, stableY := -1, -1
		var userMatch bool
		hit, err := p.wait(ctx, start, func(screen nativeScreen) (bool, error) {
			q, status, ok := screen.searchField()
			if !ok {
				// tmux can sample halfway through a Codex redraw, while the
				// caret is hidden or the footer is still being repainted.
				stableX = -1
				if missingSince.IsZero() {
					missingSince = time.Now()
				} else if time.Since(missingSince) > 2*time.Second {
					return false, errors.New("原生查找已退出")
				}
				return false, nil
			}
			missingSince = time.Time{}
			if q != anchor.text || screen.x == previousX {
				stableX = -1
				return false, nil
			}
			if strings.Contains(status, "no matches") || strings.Contains(status, "no more matches") || strings.Contains(status, "unavailable") {
				return false, errors.New("Codex 原生历史里没有找到这一轮")
			}
			if !strings.Contains(status, "accept") {
				stableX = -1
				return false, nil
			}
			user := screen.userHit(anchor.text)
			confirmed := stableX == screen.x && stableY == screen.y && userMatch == user
			stableX, stableY, userMatch = screen.x, screen.y, user
			return confirmed, nil
		})
		if err != nil {
			return err
		}
		if userMatch {
			if anchor.newer == 0 {
				return nil
			}
			anchor.newer--
		}
		// Even identical adjacent turns must acknowledge a fresh render. Moving
		// the Find caret fences Ctrl+P without modifying the query or composer.
		caret := "Home"
		if hit.x == empty.x {
			caret = "End"
		}
		previousX = hit.x
		if err = p.keys(ctx, "C-p", caret); err != nil {
			return err
		}
	}
}
