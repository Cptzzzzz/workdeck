package hub

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"workdeck/internal/protocol"
)

func TestSSHClientScopeRelayAndRevocation(t *testing.T) {
	x := setup(t)
	x.signIn(t)
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	node, other := randomID(), randomID()
	for _, id := range []string{node, other} {
		if _, e := x.h.store.db.Exec(`INSERT INTO nodes(id,name,public_key,capabilities) VALUES(?,?,?,?)`, id, "node", base64.StdEncoding.EncodeToString(pub), `["ssh-v1"]`); e != nil {
			t.Fatal(e)
		}
	}
	if code, _ := x.request(t, "POST", "/api/ssh/clients", map[string]string{"name": "test", "node_id": node}, false); code != 403 {
		t.Fatalf("missing CSRF accepted: %d", code)
	}
	code, result := x.request(t, "POST", "/api/ssh/clients", map[string]string{"name": "test", "node_id": node}, true)
	if code != 200 {
		t.Fatal(code, result)
	}
	token := result["token"].(string)
	id := result["id"].(string)
	peerCh := make(chan *websocket.Conn, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, e := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if e == nil {
			peerCh <- c
		}
	}))
	defer server.Close()
	control, _, e := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if e != nil {
		t.Fatal(e)
	}
	defer control.Close()
	peer := <-peerCh
	defer peer.Close()
	x.h.mu.Lock()
	x.h.agents[node] = &agentConn{socket: &protocol.Socket{Conn: control}, nodeID: node}
	x.h.mu.Unlock()
	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+token)
	wsbase := "ws" + strings.TrimPrefix(x.s.URL, "http")
	_, response, e := websocket.DefaultDialer.Dial(wsbase+"/api/ssh/nodes/"+other+"/connect", headers)
	if e == nil || response.StatusCode != 403 {
		t.Fatal("out-of-scope node accepted")
	}
	response.Body.Close()
	client, response, e := websocket.DefaultDialer.Dial(wsbase+"/api/ssh/nodes/"+node+"/connect", headers)
	if e != nil {
		t.Fatal(e, response)
	}
	defer client.Close()
	var msg protocol.Message
	_ = peer.SetReadDeadline(time.Now().Add(3 * time.Second))
	if e = peer.ReadJSON(&msg); e != nil || msg.Type != "ssh.attach" {
		t.Fatal(e, msg.Type)
	}
	path := "/api/agent/ssh"
	req, _ := http.NewRequest("GET", x.s.URL+path, nil)
	req.Header.Set("X-Workdeck-Node", node)
	req.Header.Set("X-Workdeck-Time", strconv.FormatInt(time.Now().Unix(), 10))
	req.Header.Set("X-Workdeck-Nonce", randomID())
	req.Header.Set("X-Workdeck-Ticket", msg.Ticket)
	req.Header.Set("X-Workdeck-Signature", base64.StdEncoding.EncodeToString(ed25519.Sign(key, []byte(signaturePayload(req)))))
	agent, response, e := websocket.DefaultDialer.Dial(wsbase+path, req.Header)
	if e != nil {
		t.Fatal(e, response)
	}
	defer agent.Close()
	if e = client.WriteMessage(websocket.BinaryMessage, []byte("test bytes")); e != nil {
		t.Fatal(e)
	}
	_ = agent.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, b, e := agent.ReadMessage()
	if e != nil || string(b) != "test bytes" {
		t.Fatal(e, string(b))
	}
	_, response, e = websocket.DefaultDialer.Dial(wsbase+path, req.Header)
	if e == nil || response.StatusCode != 401 {
		t.Fatal("replayed signed request accepted")
	}
	response.Body.Close()
	if code, _ = x.request(t, "DELETE", "/api/ssh/clients/"+id, nil, true); code != 200 {
		t.Fatal(code)
	}
	_ = client.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, _, e = client.ReadMessage(); e == nil {
		t.Fatal("revocation did not close connection")
	}
	_, response, e = websocket.DefaultDialer.Dial(wsbase+"/api/ssh/nodes/"+node+"/connect", headers)
	if e == nil || response.StatusCode != 401 {
		t.Fatal("revoked credential accepted")
	}
	response.Body.Close()
}

func TestSSHTerminalManagementScope(t *testing.T) {
	x := setup(t)
	x.signIn(t)
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	node, other := randomID(), randomID()
	for _, id := range []string{node, other} {
		if _, err := x.h.store.db.Exec("INSERT INTO nodes(id,name,public_key,capabilities) VALUES(?,?,?,?)", id, id, base64.StdEncoding.EncodeToString(pub), `[]`); err != nil {
			t.Fatal(err)
		}
	}
	allowed, denied := randomID(), randomID()
	for id, n := range map[string]string{allowed: node, denied: other} {
		if _, err := x.h.store.db.Exec("INSERT INTO terminals(id,node_id,name,cwd,desired_state,observed_state,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)", id, n, "fixture", "/tmp", "running", "running", "now", "now"); err != nil {
			t.Fatal(err)
		}
	}
	code, grant := x.request(t, "POST", "/api/ssh/clients", map[string]string{"name": "scoped", "node_id": node}, true)
	if code != 200 {
		t.Fatal(code, grant)
	}
	token := grant["token"].(string)
	call := func(method, path, bearer string) *http.Response {
		req, err := http.NewRequest(method, x.s.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	res := call("GET", "/api/ssh/terminals", "")
	if res.StatusCode != 401 {
		t.Fatal("missing auth:", res.StatusCode)
	}
	res.Body.Close()
	res = call("GET", "/api/ssh/terminals", token)
	var listing struct {
		Terminals []struct {
			ID string `json:"id"`
		} `json:"terminals"`
	}
	if res.StatusCode != 200 || json.NewDecoder(res.Body).Decode(&listing) != nil || len(listing.Terminals) != 1 || listing.Terminals[0].ID != allowed {
		t.Fatal("scope list:", res.StatusCode, listing)
	}
	res.Body.Close()
	res = call("DELETE", "/api/ssh/terminals/"+denied, token)
	if res.StatusCode != 404 {
		t.Fatal("cross-node delete:", res.StatusCode)
	}
	res.Body.Close()
	res = call("DELETE", "/api/ssh/terminals/"+allowed, token)
	if res.StatusCode != 200 {
		t.Fatal("authorized delete:", res.StatusCode)
	}
	res.Body.Close()
	if _, err := x.h.store.terminal(allowed); err == nil {
		t.Fatal("terminal still present")
	}
	if _, err := x.h.store.terminal(denied); err != nil {
		t.Fatal("other terminal removed:", err)
	}
}
