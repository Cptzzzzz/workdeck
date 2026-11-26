package hub

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"workdeck/internal/protocol"
)

const codexQuotaInterval = time.Minute

type quotaRead struct {
	done chan struct{}
	err  error
}

func (h *Hub) collectCodexQuota(ctx context.Context, id string, scheduled bool) (result error) {
	h.quotaMu.Lock()
	if h.quotaBusy == nil {
		h.quotaBusy = map[string]*quotaRead{}
	}
	if current := h.quotaBusy[id]; current != nil {
		h.quotaMu.Unlock()
		if scheduled {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-current.done:
			return current.err
		}
	}
	current := &quotaRead{done: make(chan struct{})}
	h.quotaBusy[id] = current
	h.quotaMu.Unlock()
	defer func() {
		h.quotaMu.Lock()
		current.err = result
		close(current.done)
		delete(h.quotaBusy, id)
		h.quotaMu.Unlock()
	}()
	started := time.Now()
	// A manual refresh may have finished between the scheduler's query and this read.
	if scheduled {
		var attempted int64
		if err := h.store.db.QueryRowContext(ctx, "SELECT attempted FROM codex_accounts WHERE id=?", id).Scan(&attempted); err != nil {
			return err
		}
		if attempted > started.Add(-codexQuotaInterval).Unix() {
			return nil
		}
	}
	rows, err := h.store.db.QueryContext(ctx, "SELECT b.node_id FROM codex_bindings b JOIN nodes n ON n.id=b.node_id WHERE b.account_id=? AND n.revoked=0 ORDER BY b.preferred DESC,b.node_id", id)
	if err != nil {
		return err
	}
	var nodes []string
	for rows.Next() {
		var n string
		if err = rows.Scan(&n); err != nil {
			break
		}
		nodes = append(nodes, n)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return err
	}
	if len(nodes) == 0 {
		return errors.New("账号没有已授权节点")
	}
	problem := "已授权节点均离线"
	var data any
	for _, n := range nodes {
		if !h.nodeOnline(n) {
			continue
		}
		m, e := h.accountCall(ctx, n, protocol.Message{Type: "codex.account.quota", AccountID: id})
		if e != nil {
			problem = "节点额度查询超时或连接中断"
			continue
		}
		if m.Error != "" {
			problem = m.Error
			if m.ErrorCode == "RATE_LIMITED" {
				problem = "Codex 暂时限制额度查询，将在下一轮重试"
				break
			}
			if len(problem) > 400 {
				problem = "节点额度查询失败"
			}
			continue
		}
		windows := m.Quota
		if len(windows) > 64 {
			problem = "节点额度数据无效"
			continue
		}
		valid := true
		for _, w := range windows {
			if w.Bucket == "" || len(w.Bucket) > 128 || w.Used < 0 || w.Used > 100 || w.Reset < 0 {
				valid = false
				break
			}
		}
		if !valid {
			problem = "节点额度数据无效"
			continue
		}
		if windows == nil {
			windows = []protocol.CodexQuotaWindow{}
		}
		b, e := json.Marshal(windows)
		if e != nil {
			return e
		}
		data = string(b)
		problem = ""
		break
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	at := time.Now().Unix()
	tx, err := h.store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.Exec("INSERT INTO codex_quota_samples(account_id,at,windows) VALUES(?,?,?) ON CONFLICT(account_id,at) DO UPDATE SET windows=excluded.windows", id, at, data)
	if err == nil {
		_, err = tx.Exec("UPDATE codex_accounts SET attempted=?,problem=?,sampled=CASE WHEN ? IS NULL THEN sampled ELSE ? END,windows=COALESCE(?,windows) WHERE id=?", started.Unix(), problem, data, at, data, id)
	}
	if err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	return nil
}

func (h *Hub) refreshCodexQuota(w http.ResponseWriter, r *http.Request, l login) {
	id := r.PathValue("id")
	var exists int
	if h.store.db.QueryRow("SELECT 1 FROM codex_accounts WHERE id=?", id).Scan(&exists) != nil {
		failure(w, 404, "账号不存在")
		return
	}
	if err := h.collectCodexQuota(r.Context(), id, false); err != nil {
		failure(w, 503, "查询额度失败，请稍后重试")
		return
	}
	respond(w, 200, true)
}

type quotaPoint struct {
	At      int64                       `json:"at"`
	Windows []protocol.CodexQuotaWindow `json:"windows"`
}

func (h *Hub) codexQuotaHistory(w http.ResponseWriter, r *http.Request, l login) {
	w.Header().Set("Cache-Control", "no-store")
	days := 7
	if r.URL.Query().Get("days") == "30" {
		days = 30
	}
	start := time.Now().Add(-time.Duration(days) * 24 * time.Hour).Unix()
	if raw := r.URL.Query().Get("since"); raw != "" {
		since, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || since < 0 {
			failure(w, 400, "采样时间无效")
			return
		}
		start = max(start, since)
	}
	rows, err := h.store.db.QueryContext(r.Context(), "SELECT at,windows FROM codex_quota_samples WHERE account_id=? AND at>=? ORDER BY at", r.PathValue("id"), start)
	if err != nil {
		failure(w, 500, "读取额度趋势失败")
		return
	}
	defer rows.Close()
	points := []quotaPoint{}
	for rows.Next() {
		var p quotaPoint
		var raw sql.NullString
		if err = rows.Scan(&p.At, &raw); err != nil {
			break
		}
		if raw.Valid {
			if err = json.Unmarshal([]byte(raw.String), &p.Windows); err != nil {
				break
			}
		}
		points = append(points, p)
	}
	if err != nil || rows.Err() != nil {
		failure(w, 500, "读取额度趋势失败")
		return
	}
	respond(w, 200, points)
}

func (h *Hub) runCodexAccounts(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	var nextSweep time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		now := time.Now()
		_, _ = h.store.db.ExecContext(ctx, "UPDATE codex_device_logins SET state='failed',problem='设备码已过期' WHERE state='pending' AND created<?", now.Unix()-900)
		rows, err := h.store.db.QueryContext(ctx, "SELECT id,node_id FROM codex_device_logins WHERE state='pending' AND created<?", now.Unix()-5)
		if err != nil {
			continue
		}
		var pending []loginView
		for rows.Next() {
			v := loginView{State: "pending"}
			if rows.Scan(&v.ID, &v.Node) == nil {
				pending = append(pending, v)
			}
		}
		rows.Close()
		for _, v := range pending {
			if h.nodeOnline(v.Node) {
				_, _ = h.syncLogin(ctx, v)
			}
		}
		if now.Before(nextSweep) {
			continue
		}
		nextSweep = now.Add(time.Hour)
		_, _ = h.store.db.ExecContext(ctx, "DELETE FROM codex_device_logins WHERE created<?", now.Unix()-86400)
		_, _ = h.store.db.ExecContext(ctx, "DELETE FROM codex_quota_samples WHERE at<?", now.Add(-31*24*time.Hour).Unix())
	}
}

func (h *Hub) runCodexQuota(ctx context.Context) {
	// Pending device authorizations can wait on a different node's network.
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		rows, err := h.store.db.QueryContext(ctx, "SELECT id FROM codex_accounts a WHERE attempted<=? AND EXISTS(SELECT 1 FROM codex_bindings b JOIN nodes n ON n.id=b.node_id WHERE b.account_id=a.id AND n.revoked=0)", time.Now().Add(-codexQuotaInterval).Unix())
		if err != nil {
			continue
		}
		var due []string
		for rows.Next() {
			var id string
			if rows.Scan(&id) == nil {
				due = append(due, id)
			}
		}
		rows.Close()
		for _, id := range due {
			go func() { _ = h.collectCodexQuota(ctx, id, true) }()
		}
	}
}
