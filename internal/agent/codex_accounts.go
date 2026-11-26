package agent

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"workdeck/internal/protocol"
)

type accountReply struct {
	ID     int             `json:"id"`
	Method string          `json:"method"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
	Params struct {
		LoginID string `json:"loginId"`
		Success bool   `json:"success"`
	} `json:"params"`
}

type accountProcess struct {
	cmd        *exec.Cmd
	input      io.WriteCloser
	writer     *json.Encoder
	scanner    *bufio.Scanner
	next       int
	completion *accountReply
}

func openAccountProcess(ctx context.Context, home, proxy string, shared bool) (*accountProcess, error) {
	bin, err := exec.LookPath("codex")
	if err != nil {
		return nil, errors.New("此节点未安装 Codex")
	}
	args := append([]string{"app-server", "--listen", "stdio://"}, profileArgs()...)
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = home
	options := protocol.CodexLaunchOptions{ProxyMode: "inherit"}
	if proxy != "" {
		options.ProxyMode = "custom"
		options.Proxy = proxy
		options.Approval = "never"
		options.Sandbox = "read-only"
		if err = options.Validate(); err != nil {
			return nil, err
		}
	}
	cmd.Env, err = profileEnv(proxyEnvironment(os.Environ(), options), home, shared)
	if err != nil {
		return nil, err
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	input, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		input.Close()
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		input.Close()
		return nil, errors.New("无法启动节点 Codex")
	}
	p := &accountProcess{cmd: cmd, input: input, writer: json.NewEncoder(input), scanner: bufio.NewScanner(out)}
	p.scanner.Buffer(make([]byte, 4096), 2<<20)
	var init json.RawMessage
	if p.call("initialize", map[string]any{"clientInfo": map[string]string{"name": "workdeck_accounts", "version": "1"}}, &init) != nil || p.writer.Encode(map[string]string{"method": "initialized"}) != nil {
		p.close()
		return nil, errors.New("节点 Codex 账号接口初始化失败，请检查版本")
	}
	return p, nil
}

func (p *accountProcess) close() { _ = p.input.Close(); _ = p.cmd.Cancel(); _ = p.cmd.Wait() }
func (p *accountProcess) read() (accountReply, error) {
	var msg accountReply
	if !p.scanner.Scan() || json.Unmarshal(p.scanner.Bytes(), &msg) != nil {
		return msg, errors.New("Codex 账号连接结束或超时")
	}
	if msg.Method == "account/login/completed" {
		p.completion = &msg
	}
	return msg, nil
}
func (p *accountProcess) call(method string, params, out any) error {
	p.next++
	if err := p.writer.Encode(map[string]any{"id": p.next, "method": method, "params": params}); err != nil {
		return errors.New("无法连接 Codex 账号接口")
	}
	for {
		m, err := p.read()
		if err != nil {
			return err
		}
		if m.ID != p.next {
			continue
		}
		if len(m.Error) > 0 {
			// Upstream error text can contain account or proxy details.
			if method == "account/rateLimits/read" {
				reason := strings.ToLower(string(m.Error))
				if strings.Contains(reason, "429") || strings.Contains(reason, "too many requests") {
					return errQuotaLimited
				}
				if strings.Contains(reason, "401") || strings.Contains(reason, "authentication required") {
					return errors.New("Codex 登录已失效，请重新授权")
				}
				return errors.New("额度查询失败，请检查节点网络、代理或重新授权")
			}
			return fmt.Errorf("Codex 接口 %s 调用失败，请检查版本、设备码权限及节点网络", method)
		}
		return json.Unmarshal(m.Result, out)
	}
}

type deviceFlow struct {
	finished chan struct{}
	mu       sync.Mutex
	state    protocol.CodexDeviceLogin
	problem  string
	stop     context.CancelFunc
}

func (f *deviceFlow) read() (protocol.CodexDeviceLogin, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.state, f.problem
}
func (f *deviceFlow) set(state protocol.CodexDeviceLogin, problem string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state = state
	f.problem = problem
}

func accountIdentity(p interface{ call(string, any, any) error }, home string) (protocol.CodexAccount, error) {
	var reply struct {
		UserID  string                                                 `json:"userId"`
		Account *struct{ Type, Email, PlanType, WorkspaceName string } `json:"account"`
	}
	if err := p.call("account/read", map[string]bool{"refreshToken": false}, &reply); err != nil {
		return protocol.CodexAccount{}, err
	}
	if reply.Account == nil || reply.Account.Type != "chatgpt" {
		return protocol.CodexAccount{}, errors.New("需要先使用 ChatGPT 设备码授权")
	}
	// The workspace identifier is part of the Codex-managed auth store. Decode
	// only this field; access/refresh tokens are never returned or logged.
	store, err := os.Open(filepath.Join(home, "auth.json"))
	if err != nil {
		return protocol.CodexAccount{}, errors.New("未找到设备授权凭据")
	}
	defer store.Close()
	var identity struct {
		Tokens struct {
			Workspace string `json:"account_id"`
		} `json:"tokens"`
	}
	if json.NewDecoder(io.LimitReader(store, 1<<20)).Decode(&identity) != nil || identity.Tokens.Workspace == "" {
		return protocol.CodexAccount{}, errors.New("无法确认 ChatGPT 工作空间身份")
	}
	mail := strings.ToLower(strings.TrimSpace(reply.Account.Email))
	local, domain, ok := strings.Cut(mail, "@")
	if !ok || local == "" || domain == "" || len(mail) > 320 {
		return protocol.CodexAccount{}, errors.New("Codex 返回的账号身份不完整")
	}
	hash := sha256.Sum256([]byte(mail + "\x00" + identity.Tokens.Workspace))
	return protocol.CodexAccount{ID: hex.EncodeToString(hash[:]), Email: string([]rune(local)[0]) + "•••@" + domain, Workspace: reply.Account.WorkspaceName, Plan: reply.Account.PlanType}, nil
}

func (a *Agent) loginReceipt(id string) string {
	return filepath.Join(a.sessions.dir, "codex-accounts", "grants", id+".json")
}
func (a *Agent) deviceLogin(parent context.Context, id, proxy string, ctx context.Context) (protocol.CodexDeviceLogin, error) {
	if !validID(id) {
		return protocol.CodexDeviceLogin{}, errors.New("设备授权标识无效")
	}
	a.accountMu.Lock()
	if a.flows == nil {
		a.flows = make(map[string]*deviceFlow)
	}
	if existing := a.flows[id]; existing != nil {
		a.accountMu.Unlock()
		d, _ := existing.read()
		return d, nil
	}
	lifetime, stop := context.WithTimeout(parent, 15*time.Minute)
	f := &deviceFlow{finished: make(chan struct{}), state: protocol.CodexDeviceLogin{State: "starting"}, stop: stop}
	a.flows[id] = f
	a.accountMu.Unlock()
	ready := make(chan struct{})
	go func() {
		defer stop()
		defer close(f.finished)
		var once sync.Once
		signal := func() { once.Do(func() { close(ready) }) }
		err := a.runDeviceLogin(lifetime, id, proxy, f, signal)
		if err != nil {
			f.set(protocol.CodexDeviceLogin{State: "failed"}, err.Error())
		}
		signal()
		time.AfterFunc(16*time.Minute, func() {
			a.accountMu.Lock()
			if a.flows[id] == f {
				delete(a.flows, id)
			}
			a.accountMu.Unlock()
			_ = os.Remove(a.loginReceipt(id))
		})
	}()
	select {
	case <-ready:
		d, problem := f.read()
		if problem != "" {
			return d, errors.New(problem)
		}
		return d, nil
	case <-ctx.Done():
		stop()
		return protocol.CodexDeviceLogin{}, ctx.Err()
	}
}

func (a *Agent) runDeviceLogin(ctx context.Context, id, proxy string, f *deviceFlow, signal func()) error {
	root := filepath.Dir(a.loginReceipt(id))
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(root, "device-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	p, err := openAccountProcess(ctx, stage, proxy, false)
	if err != nil {
		return err
	}
	defer p.close()
	var answer struct{ LoginID, VerificationURL, UserCode string }
	if err = p.call("account/login/start", map[string]string{"type": "chatgptDeviceCode"}, &answer); err != nil {
		return err
	}
	challenge := protocol.CodexDeviceLogin{State: "pending", Code: answer.UserCode, URL: answer.VerificationURL}
	if answer.LoginID == "" || !challenge.ValidChallenge() {
		return errors.New("Codex 返回了无效的设备授权信息")
	}
	f.set(challenge, "")
	signal()
	for p.completion == nil || p.completion.Params.LoginID != answer.LoginID {
		if _, err = p.read(); err != nil {
			return err
		}
	}
	if !p.completion.Params.Success {
		return errors.New("设备授权已取消、失败或过期")
	}
	acct, err := accountIdentity(p, stage)
	if err != nil {
		return err
	}
	dir, err := prepareProfile(a.sessions.dir, acct.ID)
	if err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	credential := filepath.Join(stage, "auth.json")
	if err = os.Chmod(credential, 0600); err != nil {
		return err
	}
	if err = os.Rename(credential, filepath.Join(dir, "auth.json")); err != nil {
		return err
	}
	done := protocol.CodexDeviceLogin{State: "complete", Account: &acct}
	if err = atomicJSON(a.loginReceipt(id), done); err != nil {
		return err
	}
	f.set(done, "")
	return nil
}

func (a *Agent) deviceStatus(id string, cancel bool) (protocol.CodexDeviceLogin, error) {
	if !validID(id) {
		return protocol.CodexDeviceLogin{}, errors.New("无效的授权请求")
	}
	a.accountMu.Lock()
	f := a.flows[id]
	a.accountMu.Unlock()
	if f != nil {
		if cancel {
			f.stop()
			<-f.finished
		}
		d, problem := f.read()
		if problem != "" {
			return d, errors.New(problem)
		}
		return d, nil
	}
	var d protocol.CodexDeviceLogin
	if b, e := os.ReadFile(a.loginReceipt(id)); e == nil && json.Unmarshal(b, &d) == nil && d.State == "complete" {
		return d, nil
	}
	return protocol.CodexDeviceLogin{State: "failed"}, errors.New("设备授权已过期或节点已重启，请重新授权")
}

var errQuotaLimited = errors.New("Codex 暂时限制额度查询，将在下一轮重试")

type limitBucket = protocol.CodexRateBucket

type codexLimits struct {
	Limits  limitBucket                 `json:"rateLimits"`
	Buckets map[string]limitBucket      `json:"rateLimitsByLimitId"`
	Reset   *protocol.CodexResetCredits `json:"rateLimitResetCredits"`
	Allowed *bool                       `json:"ordinaryUsageAllowed"`
}

func (l codexLimits) details() *protocol.CodexQuotaDetails {
	buckets := l.Buckets
	if l.Limits != (limitBucket{}) {
		key := l.Limits.ID
		if key == "" {
			key = "codex"
		}
		if buckets == nil {
			buckets = make(map[string]limitBucket)
		}
		if _, exists := buckets[key]; !exists {
			buckets[key] = l.Limits
		}
	}
	return &protocol.CodexQuotaDetails{Buckets: buckets, ResetCredits: l.Reset, OrdinaryUsageAllowed: l.Allowed}
}

func weeklyQuota(buckets map[string]limitBucket) []protocol.CodexQuotaWindow {
	out := []protocol.CodexQuotaWindow{}
	for key, b := range buckets {
		for _, w := range []*protocol.CodexRateWindow{b.Primary, b.Secondary} {
			if w != nil && w.Minutes == 7*24*60 && w.Used != nil && *w.Used >= 0 && *w.Used <= 100 && len(key) > 0 && len(key) <= 128 {
				out = append(out, protocol.CodexQuotaWindow{Bucket: key, Used: *w.Used, Reset: w.Reset})
				break
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Bucket < out[j].Bucket })
	return out
}

func (a *Agent) accountCommand(parent, ctx context.Context, m protocol.Message) protocol.Message {
	r := protocol.Message{Type: "result", RequestID: m.RequestID}
	var err error
	switch m.Type {
	case "codex.account.login", "codex.account.status", "codex.account.cancel":
		var d protocol.CodexDeviceLogin
		if m.Type == "codex.account.login" {
			d, err = a.deviceLogin(parent, m.OperationID, m.AccountProxy, ctx)
		} else {
			d, err = a.deviceStatus(m.OperationID, m.Type == "codex.account.cancel")
		}
		r.DeviceLogin = &d
	case "codex.account.quota":
		var home string
		home, err = checkedProfile(a.sessions.dir, m.AccountID)
		if err != nil {
			break
		}
		var p *accountProcess
		p, err = openAccountProcess(ctx, home, m.AccountProxy, true)
		if err != nil {
			break
		}
		defer p.close()
		var identity protocol.CodexAccount
		identity, err = accountIdentity(p, home)
		if err != nil {
			break
		}
		if identity.ID != m.AccountID {
			err = errors.New("账号身份已变化，请重新授权")
			break
		}
		var limits codexLimits
		err = p.call("account/rateLimits/read", map[string]any{}, &limits)
		if err == nil {
			r.QuotaDetails = limits.details()
			r.Quota = weeklyQuota(r.QuotaDetails.Buckets)
		}
	case "codex.account.clear":
		err = a.clearCodexProfiles()
	case "codex.account.remove":
		var home string
		home, err = profileDir(a.sessions.dir, m.AccountID)
		if err == nil {
			err = os.Remove(filepath.Join(home, "auth.json"))
			_ = os.Remove(filepath.Join(a.sessions.dir, "codex-accounts", "changes", m.AccountID))
			if errors.Is(err, os.ErrNotExist) {
				err = nil
			}
		}
	}
	if err != nil {
		r.Error = err.Error()
		if errors.Is(err, errQuotaLimited) {
			r.ErrorCode = "RATE_LIMITED"
		}
	}
	return r
}

// A killed Agent may leave an unfinished device-code process's private staging
// directory. Only this Agent owns the grants directory at startup.
func (a *Agent) cleanDeviceGrants() {
	dir := filepath.Join(a.sessions.dir, "codex-accounts", "grants")
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "device-") {
			_ = os.RemoveAll(filepath.Join(dir, e.Name()))
			continue
		}
		if validID(strings.TrimSuffix(e.Name(), ".json")) {
			info, err := e.Info()
			if err == nil && time.Since(info.ModTime()) > 16*time.Minute {
				_ = os.Remove(filepath.Join(dir, e.Name()))
			}
		}
	}
}

func accountLimitNotifier(data, id string) func(limitBucket) {
	var last string
	return func(b limitBucket) {
		windows := weeklyQuota((codexLimits{Limits: b}).details().Buckets)
		if len(windows) == 0 {
			return
		}
		encoded, _ := json.Marshal(windows)
		if string(encoded) == last {
			return
		}
		dir := filepath.Join(data, "codex-accounts", "changes")
		if os.MkdirAll(dir, 0700) == nil && atomicJSON(filepath.Join(dir, id), windows) == nil {
			last = string(encoded)
		}
	}
}

func (a *Agent) watchQuotaChanges(ctx context.Context, socket *protocol.Socket) {
	dir := filepath.Join(a.sessions.dir, "codex-accounts", "changes")
	seen := map[string]time.Time{}
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		entries, _ := os.ReadDir(dir)
		next := map[string]time.Time{}
		for _, entry := range entries {
			id := entry.Name()
			if !protocol.ValidCodexAccount(id) {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				continue
			}
			stamp := info.ModTime()
			next[id] = stamp
			if stamp != seen[id] {
				if err = socket.JSON(protocol.Message{Type: "codex.quota.changed", AccountID: id}); err != nil {
					return
				}
			}
		}
		seen = next
	}
}

func (a *Agent) clearCodexProfiles() error {
	a.accountMu.Lock()
	var active []*deviceFlow
	for _, f := range a.flows {
		active = append(active, f)
		f.stop()
	}
	a.accountMu.Unlock()
	for _, f := range active {
		<-f.finished
	}
	root := filepath.Join(a.sessions.dir, "codex-accounts")
	entries, err := os.ReadDir(filepath.Join(root, "profiles"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, entry := range entries {
		if protocol.ValidCodexAccount(entry.Name()) {
			err = os.Remove(filepath.Join(root, "profiles", entry.Name(), "auth.json"))
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	if err = os.RemoveAll(filepath.Join(root, "changes")); err != nil {
		return err
	}
	return os.RemoveAll(filepath.Join(root, "grants"))
}
