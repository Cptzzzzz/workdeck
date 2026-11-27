package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"workdeck/internal/protocol"
)

func TestCodexQuotaRecognizesWeeklyByDuration(t *testing.T) {
	var limits codexLimits
	raw := `{"rateLimits":{"primary":{"usedPercent":91,"windowDurationMins":8}},"rateLimitsByLimitId":{"codex":{"primary":{"usedPercent":0,"windowDurationMins":10080,"resetsAt":5678},"secondary":{"usedPercent":90,"windowDurationMins":300}},"other":{"secondary":{"usedPercent":37.5,"windowDurationMins":10080}},"short":{"primary":{"usedPercent":20,"windowDurationMins":300}}}}`
	if err := json.Unmarshal([]byte(raw), &limits); err != nil {
		t.Fatal(err)
	}
	got := weeklyQuota(limits.details().Buckets)
	if len(got) != 2 || got[0].Bucket != "codex" || got[0].Used != 0 || got[0].Reset != 5678 || got[1].Used != 37.5 {
		t.Fatalf("unexpected windows %#v", got)
	}
}

func TestQuotaDetailsPreserveAvailabilityAndOmitPrivateProviderFields(t *testing.T) {
	var raw codexLimits
	// The total is authoritative even when the detail list is capped.
	fixture := `{"accountId":"private-owner-id","ordinaryUsageAllowed":false,"rateLimitResetCredits":{"availableCount":3,"credits":[{"id":"private-credit-id","resetType":"codexRateLimits","status":"available","grantedAt":123,"expiresAt":456,"title":"春季奖励","description":"示例"}]},"rateLimits":{"limitId":"codex","credits":{"hasCredits":true,"unlimited":false,"balance":"3.50"},"primary":{"windowDurationMins":300,"usedPercent":0},"secondary":{"windowDurationMins":10080,"usedPercent":67},"individualLimit":{"used":"0","limit":"10","remainingPercent":100},"spendControlReached":false},"rateLimitsByLimitId":{"other":{"limitName":"Other","normalModelSlug":"demo"}}}`
	if err := json.Unmarshal([]byte(fixture), &raw); err != nil {
		t.Fatal(err)
	}
	d := raw.details()
	b := d.Buckets["codex"]
	if d.OrdinaryUsageAllowed == nil || *d.OrdinaryUsageAllowed || *d.ResetCredits.Available != 3 || len(d.ResetCredits.Cards) != 1 || *d.ResetCredits.Cards[0].Expires != 456 || d.ResetCredits.Cards[0].Title != "春季奖励" || *b.Credits.Balance != "3.50" || *b.Primary.Used != 0 || *b.Individual.Remaining != 100 || len(d.Buckets) != 2 {
		t.Fatalf("incomplete details: %#v", d)
	}
	wire, err := json.Marshal(d)
	if err != nil || strings.Contains(string(wire), "private-") {
		t.Fatal("provider identifiers leaked")
	}
	for _, tc := range []struct {
		raw        string
		serialized string
	}{
		{`{}`, `{}`},
		{`{"rateLimitResetCredits":{"availableCount":0,"credits":null}}`, `{"resetCredits":{"availableCount":0,"credits":null}}`},
		{`{"rateLimitResetCredits":{"availableCount":0,"credits":[]}}`, `{"resetCredits":{"availableCount":0,"credits":[]}}`},
	} {
		var l codexLimits
		if err := json.Unmarshal([]byte(tc.raw), &l); err != nil {
			t.Fatal(err)
		}
		got, _ := json.Marshal(l.details())
		if string(got) != tc.serialized {
			t.Fatalf("%s != %s", got, tc.serialized)
		}
	}
}

func TestCodexDeviceProfileLifecycle(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CODEX_HOME", filepath.Join(root, "ordinary"))
	t.Setenv("CODEX_SQLITE_HOME", "")
	bin := filepath.Join(root, "codex")
	script := `#!/usr/bin/env python3
import sys,json,os
def emit(msg):
 print(json.dumps(msg),flush=True)
for ln in sys.stdin:
 q=json.loads(ln); m=q["method"]; i=q.get("id")
 if i is None:continue
 if m=="initialize":result={}
 elif m=="account/login/start":
  assert q["params"]["type"]=="chatgptDeviceCode"
  result={"loginId":"test","verificationUrl":"https://auth.openai.com/codex/device","userCode":"DEMO-CODE"}
  emit({"id":i,"result":result})
  with open(os.path.join(os.environ["CODEX_HOME"],"auth.json"),"w") as f:json.dump({"tokens":{"account_id":"sample-workspace","refresh_token":"TEST_PRIVATE_VALUE"}},f)
  emit({"method":"account/login/completed","params":{"success":True,"loginId":"test"}})
  continue
 elif m=="account/read":result={"account":{"type":"chatgpt","email":"tester@example.invalid","planType":"plus","workspaceName":"sample"}}
 elif m=="account/rateLimits/read":result={"rateLimits":{"secondary":{"usedPercent":64,"windowDurationMins":10080}}}
 else:raise RuntimeError(m)
 emit({"id":i,"result":result})
`
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 unavailable")
	}
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root+":"+os.Getenv("PATH"))
	a := &Agent{sessions: &Sessions{dir: root}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	id := strings.Repeat("a", 48)
	req := protocol.Message{Type: "codex.account.login", OperationID: id}
	r := a.accountCommand(ctx, ctx, req)
	if r.Error != "" || r.DeviceLogin == nil {
		t.Fatalf("device login: %s", r.Error)
	}
	for r.DeviceLogin.State != "complete" {
		if ctx.Err() != nil {
			t.Fatal("device flow did not complete")
		}
		time.Sleep(10 * time.Millisecond)
		r = a.accountCommand(ctx, ctx, protocol.Message{Type: "codex.account.status", OperationID: id})
		if r.Error != "" {
			t.Fatal(r.Error)
		}
	}
	acct := r.DeviceLogin.Account
	wire, _ := json.Marshal(r)
	if strings.Contains(string(wire), "TEST_PRIVATE_VALUE") || strings.Contains(string(wire), "tester@") {
		t.Fatal("private credential or unmasked email on wire")
	}
	if acct.Email != "t•••@example.invalid" {
		t.Fatal(acct.Email)
	}
	r = a.accountCommand(ctx, ctx, protocol.Message{Type: "codex.account.quota", AccountID: acct.ID})
	if r.Error != "" || len(r.Quota) != 1 || r.Quota[0].Used != 64 {
		t.Fatalf("quota %#v", r)
	}
	b := &Agent{sessions: a.sessions}
	if restored, err := b.deviceStatus(id, false); err != nil || restored.Account.ID != acct.ID {
		t.Fatal("lost authorization receipt after restart")
	}
	r = a.accountCommand(ctx, ctx, protocol.Message{Type: "codex.account.remove", AccountID: acct.ID})
	if r.Error != "" {
		t.Fatal(r.Error)
	}
	if _, err := checkedProfile(root, acct.ID); err == nil {
		t.Fatal("removed account retained credentials")
	}
	if _, err := os.Lstat(filepath.Join(root, "ordinary", "auth.json")); !os.IsNotExist(err) {
		t.Fatal("node login was touched")
	}
}

func TestInstalledCodexResumesAcrossAccountProfiles(t *testing.T) {
	bin, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("Codex CLI unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
	defer cancel()
	base := t.TempDir()
	canonical := filepath.Join(base, "original")
	work := filepath.Join(base, "project")
	for _, dir := range []string{canonical, work} {
		if err = os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CODEX_HOME", canonical)
	t.Setenv("CODEX_SQLITE_HOME", "")
	t.Setenv("HOME", base)
	for _, k := range []string{"OPENAI_API_KEY", "CODEX_API_KEY", "CODEX_ACCESS_TOKEN", "WORKDECK_MANAGED_CODEX"} {
		t.Setenv(k, "")
	}
	var mu sync.Mutex
	var calls []string
	t.Setenv("NO_PROXY", "localhost,127.0.0.1")
	t.Setenv("no_proxy", "localhost,127.0.0.1")
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
		t.Setenv(k, "http://127.0.0.1:1")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/responses") || r.Method != "POST" {
			http.NotFound(w, r)
			return
		}
		var req json.RawMessage
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		calls = append(calls, r.Header.Get("Authorization")+" "+string(req))
		idx := len(calls)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		item := map[string]any{"id": fmt.Sprint("msg_", idx), "type": "message", "role": "assistant", "status": "completed", "content": []any{map[string]any{"type": "output_text", "text": "sample reply", "annotations": []any{}}}}
		resp := map[string]any{"id": fmt.Sprint("resp_", idx), "object": "response", "created_at": time.Now().Unix(), "model": "gpt-5.4", "status": "completed", "output": []any{item}}
		for _, event := range []map[string]any{{"type": "response.created", "response": map[string]any{"id": resp["id"], "status": "in_progress", "output": []any{}}}, {"type": "response.output_item.added", "output_index": 0, "item": item}, {"type": "response.output_item.done", "output_index": 0, "item": item}, {"type": "response.completed", "response": resp}} {
			b, _ := json.Marshal(event)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event["type"], b)
		}
	}))
	defer server.Close()
	config := fmt.Sprintf("model=\"gpt-5.4\"\nmodel_provider=\"localtest\"\n[model_providers.localtest]\nname=\"fixture\"\nbase_url=%q\nwire_api=\"responses\"\nrequires_openai_auth=true\nsupports_websockets=false\nrequest_max_retries=0\nstream_max_retries=0\n", server.URL+"/v1")
	config += fmt.Sprintf("\n[projects.%q]\ntrust_level=\"trusted\"\n", work)
	if err = os.WriteFile(filepath.Join(canonical, "config.toml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	seed := func(id, key string) string {
		home, e := prepareProfile(base, strings.Repeat(id, 64))
		if e != nil {
			t.Fatal(e)
		}
		if e = atomicJSON(filepath.Join(home, "auth.json"), map[string]string{"OPENAI_API_KEY": key}); e != nil {
			t.Fatal(e)
		}
		return home
	}
	a, b := seed("a", "fixture-A"), seed("b", "fixture-B")
	run := func(home string, args ...string) (string, error) {
		env, e := profileEnv(os.Environ(), home, true)
		if e != nil {
			return "", e
		}
		cmd := exec.CommandContext(ctx, bin, append([]string{"exec", "--json", "--skip-git-repo-check", "-c", `cli_auth_credentials_store="file"`}, args...)...)
		cmd.Dir = work
		cmd.Env = env
		out, e := cmd.CombinedOutput()
		if e != nil {
			return "", fmt.Errorf("Codex local fixture: %v %s", e, out)
		}
		for _, line := range strings.Split(string(out), "\n") {
			var event struct {
				Type string
				ID   string `json:"thread_id"`
			}
			if json.Unmarshal([]byte(line), &event) == nil && event.Type == "thread.started" {
				return event.ID, nil
			}
		}
		return "", fmt.Errorf("no thread ID")
	}
	id, err := run(a, "shared-origin-marker")
	if err != nil {
		t.Fatal(err)
	}
	listing, err := ListCodexHistory(ctx, work, "")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, entry := range listing.Entries {
		found = found || entry.ID == id
	}
	if !found {
		t.Fatal("node history picker cannot see profile thread")
	}
	if got, err := run(b, "resume", id, "second-profile-marker"); err != nil || got != id {
		t.Fatal("resume failed or thread ID changed", err)
	}
	verifyConversationFromInstalledCodex(t, ctx, id, b, work)
	jobs := make(chan error, 2)
	go func() { _, err := run(a, "parallel-first-marker"); jobs <- err }()
	go func() { _, err := run(b, "parallel-second-marker"); jobs <- err }()
	for range 2 {
		if err := <-jobs; err != nil {
			t.Fatal(err)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 4 || !strings.HasPrefix(calls[0], "Bearer fixture-A ") || !strings.HasPrefix(calls[1], "Bearer fixture-B ") || !strings.Contains(calls[1], "shared-origin-marker") || !strings.Contains(calls[1], "second-profile-marker") {
		t.Fatalf("cross-account authorization/context mismatch; %d requests", len(calls))
	}
	for _, call := range calls[2:] {
		if !(strings.HasPrefix(call, "Bearer fixture-A ") && strings.Contains(call, "parallel-first-marker") || strings.HasPrefix(call, "Bearer fixture-B ") && strings.Contains(call, "parallel-second-marker")) {
			t.Fatal("concurrent processes used incorrect credentials")
		}
	}

}
