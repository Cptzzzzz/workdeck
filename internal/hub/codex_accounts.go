package hub

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"workdeck/internal/protocol"
)

const codexAccountSchema = `
CREATE TABLE IF NOT EXISTS codex_accounts(id TEXT PRIMARY KEY, email TEXT NOT NULL, workspace TEXT NOT NULL, plan TEXT NOT NULL, label TEXT NOT NULL DEFAULT '', dirty INTEGER NOT NULL DEFAULT 0, attempted INTEGER NOT NULL DEFAULT 0, sampled INTEGER NOT NULL DEFAULT 0, windows TEXT NOT NULL DEFAULT '[]', problem TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS codex_bindings(account_id TEXT NOT NULL REFERENCES codex_accounts(id) ON DELETE CASCADE, node_id TEXT NOT NULL REFERENCES nodes(id), preferred INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(account_id,node_id));
CREATE UNIQUE INDEX IF NOT EXISTS codex_node_default ON codex_bindings(node_id) WHERE preferred=1;
CREATE TABLE IF NOT EXISTS codex_device_logins(id TEXT PRIMARY KEY,node_id TEXT NOT NULL REFERENCES nodes(id),state TEXT NOT NULL,created INTEGER NOT NULL,account_id TEXT NOT NULL DEFAULT '',problem TEXT NOT NULL DEFAULT '');
CREATE UNIQUE INDEX IF NOT EXISTS codex_pending_device ON codex_device_logins(node_id) WHERE state='pending';
CREATE TABLE IF NOT EXISTS codex_quota_samples(account_id TEXT NOT NULL REFERENCES codex_accounts(id) ON DELETE CASCADE, at INTEGER NOT NULL, windows TEXT, PRIMARY KEY(account_id,at));
CREATE TABLE IF NOT EXISTS codex_quota_snapshots(id INTEGER PRIMARY KEY, account_id TEXT NOT NULL REFERENCES codex_accounts(id) ON DELETE CASCADE, digest BLOB NOT NULL, reset_count INTEGER, details TEXT NOT NULL, UNIQUE(account_id,digest));
CREATE TABLE IF NOT EXISTS codex_quota_links(account_id TEXT NOT NULL, at INTEGER NOT NULL, snapshot_id INTEGER NOT NULL REFERENCES codex_quota_snapshots(id) ON DELETE CASCADE, PRIMARY KEY(account_id,at), FOREIGN KEY(account_id,at) REFERENCES codex_quota_samples(account_id,at) ON DELETE CASCADE);
CREATE INDEX IF NOT EXISTS codex_quota_links_snapshot ON codex_quota_links(snapshot_id);`

type accountBinding struct {
	Node      string `json:"node"`
	Preferred bool   `json:"preferred"`
}
type accountEntry struct {
	protocol.CodexAccount
	Label     string                      `json:"label"`
	Bindings  []accountBinding            `json:"bindings"`
	Windows   []protocol.CodexQuotaWindow `json:"windows"`
	Details   json.RawMessage             `json:"details,omitempty"`
	Sampled   int64                       `json:"sampled"`
	Attempted int64                       `json:"attempted"`
	Problem   string                      `json:"problem,omitempty"`
}
type loginView struct {
	ID      string `json:"id"`
	Node    string `json:"node"`
	State   string `json:"state"`
	Account string `json:"account_id,omitempty"`
	Problem string `json:"problem,omitempty"`
	URL     string `json:"url,omitempty"`
	Code    string `json:"code,omitempty"`
}

func (h *Hub) accountRoutes(m *http.ServeMux) {
	for pattern, handler := range map[string]func(http.ResponseWriter, *http.Request, login){
		"GET /api/codex-accounts":                         h.listCodexAccounts,
		"POST /api/nodes/{id}/codex-logins":               h.beginCodexLogin,
		"GET /api/codex-logins/{id}":                      h.readCodexLogin,
		"DELETE /api/codex-logins/{id}":                   h.cancelCodexLogin,
		"PATCH /api/codex-accounts/{id}":                  h.renameCodexAccount,
		"PUT /api/nodes/{id}/codex-default":               h.defaultCodexAccount,
		"DELETE /api/nodes/{id}/codex-accounts/{account}": h.removeCodexBinding,
		"POST /api/codex-accounts/{id}/refresh":           h.refreshCodexQuota,
		"GET /api/codex-accounts/{id}/history":            h.codexQuotaHistory,
		"GET /api/codex-accounts/{id}/history/{at}":       h.codexQuotaSample,
	} {
		m.HandleFunc(pattern, h.protected(handler))
	}
}

func (h *Hub) listCodexAccounts(w http.ResponseWriter, r *http.Request, l login) {
	w.Header().Set("Cache-Control", "no-store")
	rows, err := h.store.db.Query(`SELECT a.id,a.email,a.workspace,a.plan,a.label,a.sampled,a.attempted,a.problem,a.windows,b.node_id,b.preferred,s.details
		FROM codex_accounts a JOIN codex_bindings b ON b.account_id=a.id JOIN nodes n ON n.id=b.node_id
		LEFT JOIN codex_quota_links q ON q.account_id=a.id AND q.at=a.sampled LEFT JOIN codex_quota_snapshots s ON s.id=q.snapshot_id
		WHERE n.revoked=0 ORDER BY COALESCE(NULLIF(a.label,''),a.email),a.id,n.name`)
	if err != nil {
		failure(w, 500, "读取 Codex 账号失败")
		return
	}
	defer rows.Close()
	out := []accountEntry{}
	keys := map[string]int{}
	for rows.Next() {
		var a accountEntry
		var b accountBinding
		var windows string
		var details []byte
		if err = rows.Scan(&a.ID, &a.Email, &a.Workspace, &a.Plan, &a.Label, &a.Sampled, &a.Attempted, &a.Problem, &windows, &b.Node, &b.Preferred, &details); err != nil {
			break
		}
		i, ok := keys[a.ID]
		if !ok {
			i = len(out)
			keys[a.ID] = i
			a.Details = details
			if err = json.Unmarshal([]byte(windows), &a.Windows); err != nil {
				break
			}
			out = append(out, a)
		}
		out[i].Bindings = append(out[i].Bindings, b)
	}
	if err != nil || rows.Err() != nil {
		failure(w, 500, "读取 Codex 账号失败")
		return
	}
	respond(w, 200, out)
}

func (h *Hub) nodeAccountProxy(id string) (string, error) {
	var blob []byte
	err := h.store.db.QueryRow("SELECT proxy FROM node_codex_settings WHERE node_id=?", id).Scan(&blob)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	box, err := h.nodeProxyCipher(false)
	if err != nil || len(blob) < box.NonceSize() {
		return "", errors.New("无法读取节点代理配置")
	}
	data, err := box.Open(nil, blob[:box.NonceSize()], blob[box.NonceSize():], []byte(id))
	if err != nil {
		return "", errors.New("无法读取节点代理配置")
	}
	return string(data), nil
}

func (h *Hub) accountCall(ctx context.Context, node string, msg protocol.Message) (protocol.Message, error) {
	var caps string
	var flags []string
	if h.store.db.QueryRow("SELECT capabilities FROM nodes WHERE id=? AND revoked=0", node).Scan(&caps) != nil || json.Unmarshal([]byte(caps), &flags) != nil || !slices.Contains(flags, protocol.CodexAccountsCapability) {
		return protocol.Message{}, errors.New("请先升级此节点的 Workdeck Agent")
	}
	if !h.nodeOnline(node) {
		return protocol.Message{}, errors.New("节点当前离线")
	}
	if msg.Type == "codex.account.login" || msg.Type == "codex.account.quota" {
		p, err := h.nodeAccountProxy(node)
		if err != nil {
			return protocol.Message{}, err
		}
		msg.AccountProxy = p
	}
	return h.command(ctx, node, msg)
}

func (h *Hub) beginCodexLogin(w http.ResponseWriter, r *http.Request, l login) {
	h.nodeMu.RLock()
	defer h.nodeMu.RUnlock()
	w.Header().Set("Cache-Control", "no-store")
	node := r.PathValue("id")
	if !h.nodeOnline(node) {
		failure(w, 409, "节点当前离线")
		return
	}
	h.accountBindingsMu.Lock()
	id := randomID()
	now := time.Now().Unix()
	_, err := h.store.db.Exec("UPDATE codex_device_logins SET state='failed',problem='设备码已过期' WHERE node_id=? AND state='pending' AND created<?", node, now-900)
	if err == nil {
		_, err = h.store.db.Exec("INSERT OR IGNORE INTO codex_device_logins(id,node_id,state,created) VALUES(?,?,'pending',?)", id, node, now)
	}
	var current string
	if err != nil || h.store.db.QueryRow("SELECT id FROM codex_device_logins WHERE node_id=? AND state='pending'", node).Scan(&current) != nil {
		h.accountBindingsMu.Unlock()
		failure(w, 409, "无法创建设备授权")
		return
	}
	h.accountBindingsMu.Unlock()
	result, err := h.accountCall(r.Context(), node, protocol.Message{Type: "codex.account.login", OperationID: current})
	if err != nil {
		failure(w, 503, err.Error())
		return
	}
	v, err := h.applyDeviceResult(current, node, result)
	if err != nil {
		failure(w, 502, err.Error())
		return
	}
	respond(w, 200, v)
}

func (h *Hub) applyDeviceResult(id, node string, m protocol.Message) (loginView, error) {
	v := loginView{ID: id, Node: node, State: "pending"}
	d := m.DeviceLogin
	if d == nil {
		return v, errors.New("节点未返回设备授权状态")
	}
	switch d.State {
	case "pending":
		if !d.ValidChallenge() {
			return v, errors.New("无效的设备授权链接")
		}
		v.URL = d.URL
		v.Code = d.Code
		return v, nil
	case "starting":
		return v, nil
	case "complete":
		h.accountBindingsMu.Lock()
		defer h.accountBindingsMu.Unlock()
		a := d.Account
		if a == nil || !protocol.ValidCodexAccount(a.ID) || len(a.Email) > 320 || a.Email == "" || len(a.Plan) > 120 || len(a.Workspace) > 320 {
			return v, errors.New("节点返回的账号信息无效")
		}
		tx, err := h.store.db.Begin()
		if err != nil {
			return v, err
		}
		defer tx.Rollback()
		res, err := tx.Exec("UPDATE codex_device_logins SET state='complete',account_id=? WHERE id=? AND node_id=? AND state='pending' AND EXISTS(SELECT 1 FROM nodes WHERE id=? AND revoked=0)", a.ID, id, node, node)
		if err != nil {
			return v, err
		}
		changed, _ := res.RowsAffected()
		if changed > 0 {
			_, err = tx.Exec(`INSERT INTO codex_accounts(id,email,workspace,plan) VALUES(?,?,?,?) ON CONFLICT(id) DO UPDATE SET email=excluded.email,workspace=excluded.workspace,plan=excluded.plan,attempted=0,problem=''`, a.ID, a.Email, a.Workspace, a.Plan)
			if err == nil {
				_, err = tx.Exec("INSERT OR IGNORE INTO codex_bindings(account_id,node_id) VALUES(?,?)", a.ID, node)
			}
			if err != nil {
				return v, err
			}
		}
		if err = tx.Commit(); err != nil {
			return v, err
		}
		return h.storedLogin(id)
	default:
		v.State = "failed"
		v.Problem = "设备授权未完成，请重试"
		if m.Error != "" && len(m.Error) <= 400 {
			v.Problem = m.Error
		}
		_, err := h.store.db.Exec("UPDATE codex_device_logins SET state='failed',problem=? WHERE id=? AND node_id=? AND state='pending'", v.Problem, id, node)
		if err != nil {
			return v, err
		}
		return h.storedLogin(id)
	}
}

func (h *Hub) storedLogin(id string) (loginView, error) {
	var v loginView
	err := h.store.db.QueryRow("SELECT id,node_id,state,account_id,problem FROM codex_device_logins WHERE id=?", id).Scan(&v.ID, &v.Node, &v.State, &v.Account, &v.Problem)
	return v, err
}
func (h *Hub) syncLogin(ctx context.Context, v loginView) (loginView, error) {
	if v.State != "pending" {
		return v, nil
	}
	m, err := h.accountCall(ctx, v.Node, protocol.Message{Type: "codex.account.status", OperationID: v.ID})
	if err != nil {
		return v, err
	}
	return h.applyDeviceResult(v.ID, v.Node, m)
}
func (h *Hub) readCodexLogin(w http.ResponseWriter, r *http.Request, l login) {
	w.Header().Set("Cache-Control", "no-store")
	v, err := h.storedLogin(r.PathValue("id"))
	if err != nil {
		failure(w, 404, "未找到设备授权")
		return
	}
	v, err = h.syncLogin(r.Context(), v)
	if err != nil {
		failure(w, 503, err.Error())
		return
	}
	respond(w, 200, v)
}
func (h *Hub) cancelCodexLogin(w http.ResponseWriter, r *http.Request, l login) {
	v, err := h.storedLogin(r.PathValue("id"))
	if err != nil {
		failure(w, 404, "未找到设备授权")
		return
	}
	if v.State == "pending" {
		m, e := h.accountCall(r.Context(), v.Node, protocol.Message{Type: "codex.account.cancel", OperationID: v.ID})
		if e != nil {
			failure(w, 503, e.Error())
			return
		}
		if m.DeviceLogin != nil && m.DeviceLogin.State == "complete" {
			v, err = h.applyDeviceResult(v.ID, v.Node, m)
		} else {
			_, err = h.store.db.Exec("UPDATE codex_device_logins SET state='failed',problem='已取消授权' WHERE id=? AND state='pending'", v.ID)
			v.State = "failed"
		}
	}
	if err != nil {
		failure(w, 500, "取消授权失败")
		return
	}
	respond(w, 200, v)
}
func (h *Hub) renameCodexAccount(w http.ResponseWriter, r *http.Request, l login) {
	var in struct {
		Label string `json:"label"`
	}
	if !decode(w, r, &in) {
		return
	}
	in.Label = strings.TrimSpace(in.Label)
	if len([]rune(in.Label)) > 64 {
		failure(w, 400, "账号别名最多 64 字")
		return
	}
	res, err := h.store.db.Exec("UPDATE codex_accounts SET label=? WHERE id=?", in.Label, r.PathValue("id"))
	if err != nil {
		failure(w, 500, "保存别名失败")
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		failure(w, 404, "账号不存在")
		return
	}
	h.publishState()
	respond(w, 200, true)
}
func (h *Hub) defaultCodexAccount(w http.ResponseWriter, r *http.Request, l login) {
	var in struct {
		Account string `json:"account_id"`
	}
	if !decode(w, r, &in) {
		return
	}
	node := r.PathValue("id")
	tx, err := h.store.db.Begin()
	if err != nil {
		failure(w, 500, "无法保存默认账号")
		return
	}
	defer tx.Rollback()
	_, err = tx.Exec("UPDATE codex_bindings SET preferred=0 WHERE node_id=? AND preferred=1", node)
	if err == nil && in.Account != "" {
		var res sql.Result
		res, err = tx.Exec("UPDATE codex_bindings SET preferred=1 WHERE node_id=? AND account_id=?", node, in.Account)
		if err == nil {
			n, _ := res.RowsAffected()
			if n == 0 {
				failure(w, 409, "此账号尚未在节点授权")
				return
			}
		}
	}
	if err != nil || tx.Commit() != nil {
		failure(w, 500, "无法保存默认账号")
		return
	}
	respond(w, 200, true)
}
func (h *Hub) removeCodexBinding(w http.ResponseWriter, r *http.Request, l login) {
	node, acct := r.PathValue("id"), r.PathValue("account")
	h.accountBindingsMu.Lock()
	defer h.accountBindingsMu.Unlock()
	var pending int
	if err := h.store.db.QueryRow("SELECT COUNT(*) FROM codex_device_logins WHERE node_id=? AND state='pending'", node).Scan(&pending); err != nil || pending > 0 {
		failure(w, 409, "请先完成或取消此节点正在进行的设备授权")
		return
	}
	var active int
	if h.store.db.QueryRow("SELECT COUNT(*) FROM terminals WHERE node_id=? AND codex_account=? AND observed_state NOT IN ('closed','lost','exited')", node, acct).Scan(&active) != nil {
		failure(w, 500, "无法检查关联终端")
		return
	}
	if active > 0 {
		failure(w, 409, "请先关闭此节点上使用该账号的终端")
		return
	}
	result, err := h.accountCall(r.Context(), node, protocol.Message{Type: "codex.account.remove", AccountID: acct})
	if err != nil || result.Error != "" {
		failure(w, 409, "节点尚未确认移除凭据，请在节点在线后重试")
		return
	}
	tx, err := h.store.db.Begin()
	if err != nil {
		failure(w, 500, "无法移除账号")
		return
	}
	defer tx.Rollback()
	_, err = tx.Exec("DELETE FROM codex_bindings WHERE node_id=? AND account_id=?", node, acct)
	if err == nil {
		_, err = tx.Exec("DELETE FROM codex_accounts WHERE id=? AND NOT EXISTS(SELECT 1 FROM codex_bindings WHERE account_id=?)", acct, acct)
	}
	if err != nil || tx.Commit() != nil {
		failure(w, 500, "无法移除账号")
		return
	}
	h.publishState()
	respond(w, 200, true)
}
