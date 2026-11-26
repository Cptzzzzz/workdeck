package hub

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"workdeck/internal/protocol"
)

func TestDefaultCodexHooksAreInstalledThroughAgentControl(t *testing.T) {
	x := setup(t)
	node := randomID()
	if _, err := x.h.store.db.Exec(
		"INSERT INTO nodes(id,name,public_key) VALUES(?,?,?)",
		node,
		"hooks fixture",
		"key",
	); err != nil {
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
	client, _, err := websocket.DefaultDialer.Dial(
		"ws"+strings.TrimPrefix(server.URL, "http"),
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	peer := <-accepted
	defer client.Close()
	defer peer.Close()
	x.h.mu.Lock()
	x.h.agents[node] = &agentConn{socket: &protocol.Socket{Conn: client}, nodeID: node}
	x.h.mu.Unlock()

	result := make(chan error, 1)
	go func() {
		_ = peer.SetReadDeadline(time.Now().Add(3 * time.Second))
		var msg protocol.Message
		if err := peer.ReadJSON(&msg); err != nil {
			result <- err
			return
		}
		if msg.Type != "codex.install" {
			result <- &unexpectedHookCommand{got: msg.Type}
			return
		}
		result <- peer.WriteJSON(protocol.Message{Type: "result", RequestID: msg.RequestID})
	}()
	x.h.ensureDefaultCodexHooks(node)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}

type unexpectedHookCommand struct{ got string }

func (e *unexpectedHookCommand) Error() string { return "unexpected command: " + e.got }
