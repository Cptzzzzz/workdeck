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

// CodexQuotaDetails carries only displayable quota data. The provider's
// account identifiers and redeemable credit IDs never cross the node link.
type CodexQuotaDetails struct {
	OrdinaryUsageAllowed *bool                      `json:"ordinaryUsageAllowed,omitempty"`
	ResetCredits         *CodexResetCredits         `json:"resetCredits,omitempty"`
	Buckets              map[string]CodexRateBucket `json:"buckets,omitempty"`
}

type CodexResetCredits struct {
	Available *int `json:"availableCount"`
	// nil is unknown; an empty list means the provider returned no detail rows.
	Cards []CodexResetCard `json:"credits"`
}

type CodexResetCard struct {
	Type        string `json:"resetType,omitempty"`
	Status      string `json:"status,omitempty"`
	Granted     int64  `json:"grantedAt,omitempty"`
	Expires     *int64 `json:"expiresAt,omitempty"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
}

type CodexRateBucket struct {
	ID           string           `json:"limitId,omitempty"`
	Name         string           `json:"limitName,omitempty"`
	Model        string           `json:"normalModelSlug,omitempty"`
	Plan         string           `json:"planType,omitempty"`
	Reached      string           `json:"rateLimitReachedType,omitempty"`
	SpendReached *bool            `json:"spendControlReached,omitempty"`
	Primary      *CodexRateWindow `json:"primary,omitempty"`
	Secondary    *CodexRateWindow `json:"secondary,omitempty"`
	Credits      *CodexCredits    `json:"credits,omitempty"`
	Individual   *CodexSpendLimit `json:"individualLimit,omitempty"`
}

type CodexRateWindow struct {
	Used    *float64 `json:"usedPercent,omitempty"`
	Minutes int      `json:"windowDurationMins,omitempty"`
	Reset   int64    `json:"resetsAt,omitempty"`
}

type CodexCredits struct {
	Has       *bool   `json:"hasCredits,omitempty"`
	Unlimited *bool   `json:"unlimited,omitempty"`
	Balance   *string `json:"balance,omitempty"`
}

type CodexSpendLimit struct {
	Limit     string `json:"limit,omitempty"`
	Used      string `json:"used,omitempty"`
	Remaining *int   `json:"remainingPercent,omitempty"`
	Reset     int64  `json:"resetsAt,omitempty"`
}
