package protocol

import (
	"errors"
	"net/url"
	"strings"
)

// CodexLaunchOptions is sent once over the authenticated control channel. Its
// proxy is stored only in the node's private launch file, never in inventories.
type CodexLaunchOptions struct {
	AccountID string `json:"account_id,omitempty"`
	ProxyMode string `json:"proxy_mode"`
	Proxy     string `json:"proxy,omitempty"`
	Approval  string `json:"approval"`
	Sandbox   string `json:"sandbox"`
	Model     string `json:"model,omitempty"`
	Effort    string `json:"effort,omitempty"`
	Resume    string `json:"resume,omitempty"`
}

func (o *CodexLaunchOptions) Validate() error {
	if o == nil {
		return nil
	}
	if o.AccountID != "" && !ValidCodexAccount(o.AccountID) {
		return errors.New("Codex 账号标识无效")
	}
	switch o.ProxyMode {
	case "inherit", "none":
		if o.Proxy != "" {
			return errors.New("继承或禁用代理时不能指定代理地址")
		}
	case "custom":
		u, e := url.Parse(o.Proxy)
		if e != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "socks5" && u.Scheme != "socks5h") || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") || len(o.Proxy) > 2048 || strings.ContainsAny(o.Proxy, "\x00\r\n") {
			return errors.New("代理地址无效，请使用 HTTP、HTTPS 或 SOCKS5 地址")
		}
	default:
		return errors.New("代理模式无效")
	}
	if o.Approval != "on-request" && o.Approval != "never" {
		return errors.New("审批模式无效")
	}
	if o.Sandbox != "read-only" && o.Sandbox != "workspace-write" && o.Sandbox != "danger-full-access" {
		return errors.New("沙箱模式无效")
	}
	switch o.Effort {
	case "", "minimal", "low", "medium", "high", "xhigh":
	default:
		return errors.New("推理强度无效")
	}
	if len(o.Model) > 128 || strings.ContainsAny(o.Model, "\x00\r\n") {
		return errors.New("模型名称无效")
	}
	if o.Resume != "" {
		if len(o.Resume) > 64 {
			return errors.New("会话标识无效")
		}
		for _, c := range o.Resume {
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c == '-') {
				return errors.New("会话标识无效")
			}
		}
	}
	return nil
}

// Deliberately excludes the goal objective and conversation contents.
type CodexGoal struct {
	Status          string `json:"status"`
	TokensUsed      int64  `json:"tokens_used"`
	TokenBudget     *int64 `json:"token_budget,omitempty"`
	TimeUsedSeconds int64  `json:"time_used_seconds"`
	CreatedAt       int64  `json:"created_at"`
	UpdatedAt       int64  `json:"updated_at,omitempty"`
}

type CodexHistoryEntry struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Cwd       string `json:"cwd"`
	UpdatedAt int64  `json:"updated_at"`
}

type CodexHistory struct {
	Cwd     string              `json:"cwd"`
	RunUser string              `json:"run_user,omitempty"`
	Entries []CodexHistoryEntry `json:"entries"`
	Cursor  string              `json:"cursor,omitempty"`
}

const CodexConversationCapability = "codex-conversation-v1"
const CodexNativeJumpCapability = "codex-native-jump-v1"

type CodexJump struct {
	Thread string `json:"thread"`
	Turn   string `json:"turn"`
}

func (j *CodexJump) Valid() bool {
	return j != nil && j.Turn != "" && (CodexConversationQuery{Thread: j.Thread, Turn: j.Turn}).Valid()
}

type CodexConversationQuery struct {
	Thread string `json:"thread,omitempty"`
	Turn   string `json:"turn,omitempty"`
	Cursor string `json:"cursor,omitempty"`
	Search string `json:"search,omitempty"`
}

func ValidThreadID(id string) bool {
	if len(id) != 36 {
		return false
	}
	for i, ch := range id {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if ch != '-' {
				return false
			}
		} else if !strings.ContainsRune("0123456789abcdefABCDEF", ch) {
			return false
		}
	}
	return true
}

func (q CodexConversationQuery) Valid() bool {
	if len(q.Cursor) > 4096 || len(q.Search) > 512 || strings.ContainsRune(q.Cursor+q.Search, 0) || q.Thread != "" && !ValidThreadID(q.Thread) {
		return false
	}
	if q.Turn != "" {
		if q.Thread == "" || len(q.Turn) > 128 || q.Search != "" {
			return false
		}
		for _, c := range q.Turn {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				return false
			}
		}
	}
	return true
}

// Conversation content travels only in a requested response, never in inventory.
type CodexConversationPage struct {
	Thread string             `json:"thread"`
	Cursor string             `json:"cursor,omitempty"`
	Turns  []CodexTurnPreview `json:"turns,omitempty"`
	Items  []CodexVisibleItem `json:"items,omitempty"`
}

type CodexTurnPreview struct {
	ID      string `json:"id"`
	Prompt  string `json:"prompt"`
	Started int64  `json:"started,omitempty"`
}

type CodexVisibleItem struct {
	Role      string `json:"role"`
	Text      string `json:"text"`
	Continued bool   `json:"continued,omitempty"`
}
