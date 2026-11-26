package hub

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"workdeck/internal/protocol"
)

func TestRevokeNodeClosesAllTerminalRecordsWhenOffline(t *testing.T) {
	x := setup(t)
	x.signIn(t)
	node := randomID()
	if _, err := x.h.store.db.Exec("INSERT INTO nodes(id,name,public_key) VALUES(?,?,?)", node, "offline node", "key"); err != nil {
		t.Fatal(err)
	}
	terminals := []string{randomID(), randomID()}
	for _, id := range terminals {
		if _, err := x.h.store.db.Exec("INSERT INTO terminals("+terminalFields+") VALUES(?,?,?,?,?,?,?,?,?,NULL)", id, node, "terminal", "/tmp", "running", "running", now(), now(), ""); err != nil {
			t.Fatal(err)
		}
	}
	if code, body := x.request(t, "DELETE", "/api/nodes/"+node, nil, true); code != http.StatusOK {
		t.Fatal(code, body)
	}
	for _, id := range terminals {
		record, err := x.h.store.terminal(id)
		if !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("offline terminal was not closed in Workdeck: %+v (%v)", record, err)
		}
	}
	var revoked int
	if err := x.h.store.db.QueryRow("SELECT revoked FROM nodes WHERE id=?", node).Scan(&revoked); err != nil || revoked != 1 {
		t.Fatalf("node identity was not revoked: %d (%v)", revoked, err)
	}
}

func TestRevokeNodeSendsCloseForOnlineTerminals(t *testing.T) {
	x := setup(t)
	x.signIn(t)
	node, terminal := randomID(), randomID()
	if _, err := x.h.store.db.Exec("INSERT INTO nodes(id,name,public_key) VALUES(?,?,?)", node, "online node", "key"); err != nil {
		t.Fatal(err)
	}
	if _, err := x.h.store.db.Exec("INSERT INTO terminals("+terminalFields+") VALUES(?,?,?,?,?,?,?,?,?,NULL)", terminal, node, "terminal", "/tmp", "running", "running", now(), now(), ""); err != nil {
		t.Fatal(err)
	}
	accepted := make(chan *websocket.Conn, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err == nil {
			accepted <- conn
		}
	}))
	defer server.Close()
	client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	peer := <-accepted
	defer client.Close()
	defer peer.Close()
	x.h.mu.Lock()
	x.h.agents[node] = &agentConn{socket: &protocol.Socket{Conn: client}, nodeID: node}
	x.h.mu.Unlock()
	go func() {
		for {
			var response protocol.Message
			if client.ReadJSON(&response) != nil {
				return
			}
			x.h.mu.Lock()
			pending, exists := x.h.requests[response.RequestID]
			x.h.mu.Unlock()
			if exists && pending.nodeID == node {
				pending.ch <- response
			}
		}
	}()

	result := make(chan error, 1)
	go func() {
		_ = peer.SetReadDeadline(time.Now().Add(3 * time.Second))
		var command protocol.Message
		if err := peer.ReadJSON(&command); err != nil {
			result <- err
			return
		}
		if command.Type != "close" || command.TerminalID != terminal {
			result <- fmt.Errorf("unexpected command: %s for %s", command.Type, command.TerminalID)
			return
		}
		result <- peer.WriteJSON(protocol.Message{
			Type:      "result",
			RequestID: command.RequestID,
			Session:   &protocol.Session{ID: terminal, State: "closed"},
		})
	}()
	if code, body := x.request(t, "DELETE", "/api/nodes/"+node, nil, true); code != http.StatusOK {
		t.Fatal(code, body)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	record, err := x.h.store.terminal(terminal)
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("online terminal was not closed: %+v (%v)", record, err)
	}
}

func TestDeleteTerminalDropsContentAndRetainsOnlyOfflineCleanup(t *testing.T) {
	x := setup(t)
	x.signIn(t)
	node, id := randomID(), randomID()
	db := x.h.store.db
	if _, err := db.Exec("INSERT INTO nodes(id,name,public_key) VALUES(?,?,?)", node, "node", "key"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO terminals("+terminalFields+") VALUES(?,?,?,?,?,?,?,?,?,NULL)", id, node, "private", "/private", "running", "running", now(), now(), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO terminal_tasks(terminal_id,note) VALUES(?,?)", id, "note"); err != nil {
		t.Fatal(err)
	}
	if _, err := x.h.store.reserveWorkspace(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if code, _ := x.request(t, "DELETE", "/api/terminals/"+id, nil, true); code != 200 {
			t.Fatal(code)
		}
	}
	x.h.applyInventory(node, protocol.Message{Type: "inventory", Sessions: []protocol.Session{{ID: id, State: "running"}}, Capabilities: []string{"terminal-purge-v1"}})
	for _, table := range []string{"terminals", "workspaces", "terminal_tasks", "feishu_outbox", "terminal_cleanup"} {
		var n int
		if err := db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if table == "terminal_cleanup" && n != 1 || table != "terminal_cleanup" && n != 0 {
			t.Fatal(table, n)
		}
	}
}

func TestInventoryPurgesHistoricalClosedOnlyOnOwningNode(t *testing.T) {
	x := setup(t)
	node, other, gone, unknownLive, foreign := randomID(), randomID(), randomID(), randomID(), randomID()
	db := x.h.store.db
	for _, n := range []string{node, other} {
		if _, err := db.Exec("INSERT INTO nodes(id,name,public_key) VALUES(?,?,?)", n, "node", "key"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec("INSERT INTO terminals("+terminalFields+") VALUES(?,?,?,?,?,?,?,?,?,NULL)", foreign, other, "other", "/tmp", "running", "running", now(), now(), ""); err != nil {
		t.Fatal(err)
	}
	x.h.applyInventory(node, protocol.Message{Capabilities: []string{"terminal-purge-v1"}, Sessions: []protocol.Session{{ID: gone, State: "closed"}, {ID: unknownLive, State: "running"}, {ID: foreign, State: "closed"}}})
	var count int
	var id string
	if err := db.QueryRow("SELECT count(*),coalesce(min(id),'') FROM terminal_cleanup WHERE node_id=?", node).Scan(&count, &id); err != nil || count != 1 || id != gone {
		t.Fatal("unexpected cleanup", count, id, err)
	}
	if t2, err := x.h.store.terminal(foreign); err != nil || t2.State != "running" {
		t.Fatal("other terminal changed")
	}
}

func TestRevokedAgentOnlyCompletesItsOwnQueuedPurge(t *testing.T) {
	x := setup(t)
	node, id := randomID(), randomID()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	db := x.h.store.db
	if _, err = db.Exec("INSERT INTO nodes(id,name,public_key,revoked) VALUES(?,?,?,1)", node, "retired", base64.StdEncoding.EncodeToString(pub)); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT INTO terminal_cleanup VALUES(?,?)", id, node); err != nil {
		t.Fatal(err)
	}
	dial := func(path string) (*websocket.Conn, *http.Response, error) {
		req, _ := http.NewRequest("GET", x.s.URL+path, nil)
		req.Header.Set("X-Workdeck-Node", node)
		req.Header.Set("X-Workdeck-Time", strconv.FormatInt(time.Now().Unix(), 10))
		req.Header.Set("X-Workdeck-Nonce", randomID())
		req.Header.Set("X-Workdeck-Signature", base64.StdEncoding.EncodeToString(ed25519.Sign(key, []byte(signaturePayload(req)))))
		return websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(x.s.URL, "http")+path, req.Header)
	}
	denied := func(path string) {
		t.Helper()
		c, r, e := dial(path)
		if c != nil {
			c.Close()
		}
		if e == nil || r == nil || r.StatusCode != 401 {
			t.Fatal("revoked endpoint accepted", path, e, r)
		}
		r.Body.Close()
	}
	denied("/api/agent/data")
	for _, replyID := range []string{randomID(), id} {
		c, _, err := dial("/api/agent/control")
		if err != nil {
			t.Fatal(err)
		}
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		if err := c.WriteJSON(protocol.Message{Type: "inventory", Capabilities: []string{"terminal-purge-v1"}}); err != nil {
			t.Fatal(err)
		}
		var msg protocol.Message
		if err := c.ReadJSON(&msg); err != nil || msg.Type != "purge" || msg.TerminalID != id || x.h.nodeOnline(node) {
			t.Fatal(msg, err)
		}
		if err := c.WriteJSON(protocol.Message{Type: "result", RequestID: msg.RequestID, Session: &protocol.Session{ID: replyID, State: "closed"}}); err != nil {
			t.Fatal(err)
		}
		if err := c.ReadJSON(&msg); err == nil {
			t.Fatal("revoked connection kept open")
		}
		c.Close()
	}
	denied("/api/agent/control")
}
