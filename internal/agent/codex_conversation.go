package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"workdeck/internal/protocol"
)

// Only material intended for the transcript viewer is decoded. Tool arguments,
// raw execution output and internal reasoning are not part of the viewer.
type conversationItem struct {
	Type    string `json:"type"`
	Text    string `json:"text"`
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}

func (i conversationItem) visible() (role, text string) {
	switch i.Type {
	case "userMessage":
		var parts []string
		for _, p := range i.Content {
			switch p.Type {
			case "text":
				if strings.TrimSpace(p.Text) != "" {
					parts = append(parts, p.Text)
				}
			case "image", "localImage":
				parts = append(parts, "[图片]")
			case "mention", "skill":
				parts = append(parts, "[引用]")
			}
		}
		return "user", strings.Join(parts, "\n")
	case "agentMessage":
		return "assistant", i.Text
	case "plan":
		return "plan", i.Text
	}
	return "", ""
}

// Limit bytes rather than characters so a page fits the node control frame.
func clipConversation(s string, limit int) (string, bool) {
	if len(s) <= limit {
		return s, false
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit], true
}

func (s *Sessions) conversation(ctx context.Context, id string, q *protocol.CodexConversationQuery) (*protocol.CodexConversationPage, error) {
	if !validID(id) || q == nil || !q.Valid() {
		return nil, errors.New("对话查询参数无效")
	}
	session, thread, err := s.boundConversation(id, q.Thread)
	if err != nil {
		return nil, err
	}
	page := &protocol.CodexConversationPage{Thread: thread}
	err = withHistoryCall(ctx, session, "", func(call historyCall) error {
		if q.Turn != "" {
			return conversationItems(call, page, *q)
		}
		return conversationTurns(call, page, *q)
	})
	return page, err
}

func (s *Sessions) boundConversation(id, expected string) (protocol.Session, string, error) {
	session, err := s.read(id)
	if err != nil || session.ID != id || session.State == "closed" {
		return session, "", errors.New("终端已关闭或不存在")
	}
	thread := ""
	if obs := s.codexObservation(id); obs != nil {
		thread = obs.ThreadID
	}
	if !protocol.ValidThreadID(thread) {
		var launch struct {
			Thread string `json:"thread"`
		}
		if b, e := os.ReadFile(managedPath(s.dir, id)); e == nil && json.Unmarshal(b, &launch) == nil {
			thread = launch.Thread
		}
	}
	if !protocol.ValidThreadID(thread) {
		return session, "", errors.New("尚未取得当前 Codex 对话标识，可以使用终端原文查找")
	}
	if expected != "" && expected != thread {
		return session, "", errors.New("终端已切换对话，请重新打开对话目录")
	}
	return session, thread, nil
}

type conversationTurn struct {
	ID      string             `json:"id"`
	Started int64              `json:"startedAt"`
	Items   []conversationItem `json:"items"`
}
type turnSummaries struct {
	Data []conversationTurn `json:"data"`
	Next string             `json:"nextCursor"`
}

func listTurnSummaries(call historyCall, thread, cursor string, limit int) (turnSummaries, error) {
	var result turnSummaries
	params := map[string]any{"threadId": thread, "limit": limit, "itemsView": "summary", "sortDirection": "desc"}
	if cursor != "" {
		params["cursor"] = cursor
	}
	err := call("thread/turns/list", params, &result)
	return result, err
}

func conversationTurns(call historyCall, page *protocol.CodexConversationPage, q protocol.CodexConversationQuery) error {
	result, err := listTurnSummaries(call, page.Thread, q.Cursor, 20)
	if err != nil {
		return err
	}
	needle := strings.ToLower(strings.TrimSpace(q.Search))
	for _, t := range result.Data {
		var prompts []string
		for _, i := range t.Items {
			if role, text := i.visible(); role == "user" && text != "" {
				prompts = append(prompts, text)
			}
		}
		prompt := strings.Join(strings.Fields(strings.Join(prompts, " ")), " ")
		if prompt == "" {
			prompt = "自动继续"
		}
		if needle != "" && !strings.Contains(strings.ToLower(prompt), needle) {
			continue
		}
		title, cut := clipConversation(prompt, 480)
		if cut {
			title += "…"
		}
		page.Turns = append(page.Turns, protocol.CodexTurnPreview{ID: t.ID, Prompt: title, Started: t.Started})
	}
	page.Cursor = result.Next
	return nil
}

// Codex cursors advance by item. For a long message, keep its page cursor
// and byte position so readers can fetch the rest without losing any text.
type itemPosition struct {
	Page   string `json:"p,omitempty"`
	Row    int    `json:"r,omitempty"`
	Offset int    `json:"b,omitempty"`
}

func (p itemPosition) encode() string {
	data, _ := json.Marshal(p)
	return "wd1." + base64.RawURLEncoding.EncodeToString(data)
}

func decodeItemPosition(cursor string) (itemPosition, error) {
	raw, ok := strings.CutPrefix(cursor, "wd1.")
	if !ok {
		return itemPosition{Page: cursor}, nil
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	var p itemPosition
	if err != nil || json.Unmarshal(data, &p) != nil || p.Row < 0 || p.Row >= 16 || p.Offset < 0 || p.Offset > 8<<20 {
		return p, errors.New("消息分页位置无效")
	}
	return p, nil
}

func conversationItems(call historyCall, page *protocol.CodexConversationPage, q protocol.CodexConversationQuery) error {
	var result struct {
		Data []struct {
			Turn string           `json:"turnId"`
			Item conversationItem `json:"item"`
		} `json:"data"`
		Next string `json:"nextCursor"`
	}
	// Defer bulky command output inside Codex; only visible messages are relayed.
	params := map[string]any{"threadId": page.Thread, "turnId": q.Turn, "sortDirection": "asc", "limit": 16, "deferOutput": map[string]any{}}
	position, err := decodeItemPosition(q.Cursor)
	if err != nil {
		return err
	}
	cursor := position.Page
	for n := 0; n < 4; n++ {
		if cursor != "" {
			params["cursor"] = cursor
		}
		result.Data = nil
		result.Next = ""
		if err := call("thread/items/list", params, &result); err != nil {
			return err
		}
		free := 64 << 10
		for index, row := range result.Data {
			if index < position.Row {
				continue
			}
			if row.Turn != q.Turn {
				continue
			}
			role, text := row.Item.visible()
			if text == "" {
				continue
			}
			offset := 0
			if index == position.Row {
				offset = position.Offset
			}
			if offset > len(text) || offset < len(text) && !utf8.RuneStart(text[offset]) {
				return errors.New("消息已变化，请重新读取本轮内容")
			}
			content, cut := clipConversation(text[offset:], free)
			if content != "" {
				page.Items = append(page.Items, protocol.CodexVisibleItem{Role: role, Text: content, Continued: offset > 0})
				free -= len(content)
			}
			if cut {
				page.Cursor = (itemPosition{Page: cursor, Row: index, Offset: offset + len(content)}).encode()
				return nil
			}
		}
		page.Cursor = result.Next
		if page.Cursor == "" || len(page.Items) > 0 {
			break
		}
		if page.Cursor == cursor {
			return errors.New("Codex 历史分页未前进")
		}
		cursor = page.Cursor
		position = itemPosition{}
	}
	return nil
}

// These toolbar shortcuts do not provide any text to the foreground process.
func (s *Sessions) navigateCodex(id string, find bool) {
	info, err := s.tmuxRun(id, "display-message", "-p", "-t", "main:0.0", "#{pane_pid}:#{alternate_on}:#{pane_current_command}")
	if err != nil {
		return
	}
	fields := strings.SplitN(strings.TrimSpace(string(info)), ":", 3)
	if len(fields) != 3 {
		return
	}
	pid, err := strconv.Atoi(fields[0])
	if err != nil || pid <= 0 {
		return
	}
	// A shell may have a background Codex while a different program owns the
	// foreground. Only send navigation keys to Codex or its terminal wrapper.
	pane := nativeScreen{command: fields[2], alternate: fields[1] == "1"}
	if !pane.codexForeground() || !codexProcesses().hasCodex(pid) {
		if !find {
			_ = s.leaveHistory(id)
		}
		return
	}
	_ = s.leaveHistory(id)
	key := "C-End"
	if find {
		key = "F3"
	}
	_, _ = s.tmuxRun(id, "send-keys", "-t", "main:0.0", key)
}
