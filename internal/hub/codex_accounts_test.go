package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"workdeck/internal/protocol"
)

func TestCodexAccountsBindingsDefaultsAndSamples(t *testing.T) {
	x := setup(t)
	h := x.h
	db := h.store.db
	one, two := randomID(), randomID()
	for _, n := range []string{one, two} {
		if _, err := db.Exec("INSERT INTO nodes(id,name,public_key) VALUES(?,?,?)", n, "test", n); err != nil {
			t.Fatal(err)
		}
	}
	register := func(node, id string) {
		grant := randomID()
		if _, err := db.Exec("INSERT INTO codex_device_logins(id,node_id,state,created) VALUES(?,?,'pending',?)", grant, node, time.Now().Unix()); err != nil {
			t.Fatal(err)
		}
		m := protocol.Message{DeviceLogin: &protocol.CodexDeviceLogin{State: "complete", Account: &protocol.CodexAccount{ID: id, Email: "a•••@example.invalid", Plan: "plus"}}}
		for i := 0; i < 2; i++ {
			v, err := h.applyDeviceResult(grant, node, m)
			if err != nil || v.Account != id || v.State != "complete" {
				t.Fatal("completion not idempotent", v, err)
			}
		}
	}
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	register(one, a)
	register(two, a)
	register(one, b)
	rec := httptest.NewRecorder()
	h.listCodexAccounts(rec, httptest.NewRequest("GET", "/api/codex-accounts", nil), login{})
	var rows []accountEntry
	if json.Unmarshal(rec.Body.Bytes(), &rows) != nil || len(rows) != 2 || len(rows[0].Bindings) != 2 {
		t.Fatal(rec.Body.String())
	}
	for _, id := range []string{a, b} {
		req := httptest.NewRequest("PUT", "/", strings.NewReader(`{"account_id":"`+id+`"}`))
		req.Header.Set("Content-Type", "application/json")
		req.SetPathValue("id", one)
		w := httptest.NewRecorder()
		h.defaultCodexAccount(w, req, login{})
		if w.Code != 200 {
			t.Fatal(w.Body.String())
		}
	}
	var pref string
	if db.QueryRow("SELECT account_id FROM codex_bindings WHERE node_id=? AND preferred=1", one).Scan(&pref) != nil || pref != b {
		t.Fatal(pref)
	}
	if _, err := db.Exec("UPDATE codex_accounts SET sampled=1,windows=? WHERE id=?", `[{"bucket":"codex","used":0}]`, a); err != nil {
		t.Fatal(err)
	}
	if err := h.collectCodexQuota(context.Background(), a, false); err != nil {
		t.Fatal(err)
	}
	var sampled int
	var problem, windows string
	if err := db.QueryRow("SELECT sampled,problem,windows FROM codex_accounts WHERE id=?", a).Scan(&sampled, &problem, &windows); err != nil || sampled != 1 || problem == "" || !strings.Contains(windows, "codex") {
		t.Fatal("offline sampling must retain last success")
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.SetPathValue("id", a)
	rec = httptest.NewRecorder()
	h.codexQuotaHistory(rec, req, login{})
	var points []quotaPoint
	if json.Unmarshal(rec.Body.Bytes(), &points) != nil || len(points) != 1 || points[0].Windows != nil {
		t.Fatal("offline period must be a gap", rec.Body.String())
	}
	_, err := db.Exec("INSERT INTO terminals("+terminalFields+",codex_account) VALUES(?,?,?,?,?,?,?,?,?,NULL,?)", randomID(), one, "demo", "/", "running", "running", now(), now(), "", a)
	if err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest("DELETE", "/", nil)
	req.SetPathValue("id", one)
	req.SetPathValue("account", a)
	rec = httptest.NewRecorder()
	h.removeCodexBinding(rec, req, login{})
	if rec.Code != 409 || !strings.Contains(rec.Body.String(), "关闭") {
		t.Fatal(rec.Code, rec.Body.String())
	}
	if c, _ := x.request(t, "GET", "/api/codex-accounts", nil, false); c != http.StatusUnauthorized {
		t.Fatal("unauthenticated listing", c)
	}
	x.signIn(t)
	if c, _ := x.request(t, "POST", "/api/nodes/"+one+"/codex-logins", nil, false); c != http.StatusForbidden {
		t.Fatal("missing CSRF accepted", c)
	}
}

func TestCodexQuotaSamplesIdleAccountsEveryMinute(t *testing.T) {
	h := setup(t).h
	db := h.store.db
	node := randomID()
	if _, err := db.Exec("INSERT INTO nodes(id,name,public_key) VALUES(?,?,?)", node, "test", node); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	idle, fresh := strings.Repeat("a", 64), strings.Repeat("b", 64)
	for id, at := range map[string]int64{idle: now - 65, fresh: now - 15} {
		if _, err := db.Exec("INSERT INTO codex_accounts(id,email,workspace,plan,attempted) VALUES(?, 'test', '', '', ?)", id, at); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("INSERT INTO codex_bindings(account_id,node_id) VALUES(?,?)", id, node); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); h.runCodexQuota(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	samples := func(id string) int {
		t.Helper()
		var n int
		if err := db.QueryRow("SELECT COUNT(*) FROM codex_quota_samples WHERE account_id=?", id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	deadline := time.Now().Add(12 * time.Second)
	for samples(idle) == 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if samples(idle) != 1 || samples(fresh) != 0 {
		t.Fatal("the idle account should be due after one minute, the fresh account should not")
	}
	if err := h.collectCodexQuota(ctx, fresh, true); err != nil || samples(fresh) != 0 {
		t.Fatalf("stale scheduled refresh was not skipped: %v", err)
	}
	if err := h.collectCodexQuota(ctx, fresh, false); err != nil || samples(fresh) != 1 {
		t.Fatalf("manual refresh should still be immediate: %v", err)
	}
	// An open chart resumes at its last timestamp without re-reading older samples.
	for _, at := range []int64{now - 3600, now - 60} {
		if _, err := db.Exec("INSERT INTO codex_quota_samples(account_id,at) VALUES(?,?)", idle, at); err != nil {
			t.Fatal(err)
		}
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/?days=30&since="+strconv.FormatInt(now-60, 10), nil)
	req.SetPathValue("id", idle)
	h.codexQuotaHistory(rec, req, login{})
	var points []quotaPoint
	if json.Unmarshal(rec.Body.Bytes(), &points) != nil || len(points) != 2 || points[0].At != now-60 {
		t.Fatal("expected an inclusive history cursor", rec.Body.String())
	}
}

func TestQuotaSnapshotsHistoryRetentionAndIsolation(t *testing.T) {
	h := setup(t).h
	db := h.store.db
	id, other, node := strings.Repeat("a", 64), strings.Repeat("b", 64), randomID()
	if _, err := db.Exec("INSERT INTO nodes(id,name,public_key) VALUES(?,?,?)", node, "test", node); err != nil {
		t.Fatal(err)
	}
	for _, acct := range []string{id, other} {
		if _, err := db.Exec("INSERT INTO codex_accounts(id,email,workspace,plan) VALUES(?,'test','','')", acct); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("INSERT INTO codex_bindings(account_id,node_id) VALUES(?,?)", acct, node); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	zero, three := 0, 3
	last := time.Now().Unix()
	windows := `[{"bucket":"codex","used":32}]`
	save := func(at int64, w *string, count *int) {
		t.Helper()
		var d *protocol.CodexQuotaDetails
		if count != nil {
			d = &protocol.CodexQuotaDetails{ResetCredits: &protocol.CodexResetCredits{Available: count}}
		}
		if err := h.saveCodexQuota(ctx, id, at, at, "", w, d); err != nil {
			t.Fatal(err)
		}
	}
	save(last-240, &windows, nil) // old Agent
	save(last-180, &windows, &three)
	save(last-120, &windows, &three)
	save(last-60, &windows, &zero)
	save(last-60, nil, nil) // simultaneous failed manual read must not erase success
	save(last, nil, nil)
	countRows := func(table string, want int) {
		t.Helper()
		var n int
		if err := db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil || n != want {
			t.Fatalf("%s: count=%d expected=%d err=%v", table, n, want, err)
		}
	}
	countRows("codex_quota_snapshots", 2)
	req := httptest.NewRequest("GET", "/", nil)
	req.SetPathValue("id", id)
	rec := httptest.NewRecorder()
	h.codexQuotaHistory(rec, req, login{})
	var points []quotaPoint
	if err := json.Unmarshal(rec.Body.Bytes(), &points); err != nil || len(points) != 5 || points[0].ResetCount != nil || *points[1].ResetCount != 3 || *points[3].ResetCount != 0 || points[4].ResetCount != nil || points[4].Windows != nil || strings.Contains(rec.Body.String(), "credits") {
		t.Fatal("invalid sparse history", rec.Body.String())
	}
	req.SetPathValue("at", strconv.FormatInt(last-180, 10))
	rec = httptest.NewRecorder()
	h.codexQuotaSample(rec, req, login{})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"availableCount":3`) {
		t.Fatal("missing archived details", rec.Body.String())
	}
	req.SetPathValue("id", other)
	rec = httptest.NewRecorder()
	h.codexQuotaSample(rec, req, login{})
	if rec.Code != 404 {
		t.Fatal("details exposed across accounts")
	}
	h.pruneCodexQuota(ctx, last+1)
	countRows("codex_quota_snapshots", 1)
	countRows("codex_quota_samples", 1)
	rec = httptest.NewRecorder()
	h.listCodexAccounts(rec, req, login{})
	if !strings.Contains(rec.Body.String(), `"availableCount":0`) {
		t.Fatal("last successful inventory not retained", rec.Body.String())
	}
	save(last-60, &windows, nil) // legacy sample replaces the same second
	countRows("codex_quota_links", 0)
	if _, err := db.Exec("DELETE FROM codex_accounts WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	countRows("codex_quota_snapshots", 0)
	countRows("codex_quota_samples", 0)
}
