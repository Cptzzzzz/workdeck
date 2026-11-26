package protocol

import (
	"encoding/hex"
	"net/url"
	"strings"
)

const CodexAccountsCapability = "codex-accounts-v1"

func ValidCodexAccount(id string) bool {
	_, err := hex.DecodeString(id)
	return len(id) == 64 && err == nil && strings.ToLower(id) == id
}

// Only these display fields cross the node control channel. Credentials remain in Codex's store.
type CodexAccount struct {
	ID        string `json:"id"`
	Email     string `json:"email"`
	Workspace string `json:"workspace,omitempty"`
	Plan      string `json:"plan,omitempty"`
}

type CodexDeviceLogin struct {
	State   string        `json:"state"`
	URL     string        `json:"url,omitempty"`
	Code    string        `json:"code,omitempty"`
	Account *CodexAccount `json:"account,omitempty"`
}

func (d CodexDeviceLogin) ValidChallenge() bool {
	u, err := url.Parse(d.URL)
	if err != nil || u.Scheme != "https" || u.User != nil || (u.Host != "auth.openai.com" && u.Host != "chatgpt.com") || len(d.URL) > 1024 || len(d.Code) < 3 || len(d.Code) > 32 {
		return false
	}
	for _, r := range d.Code {
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}

type CodexQuotaWindow struct {
	Bucket string  `json:"bucket"`
	Used   float64 `json:"used"`
	Reset  int64   `json:"reset,omitempty"`
}
