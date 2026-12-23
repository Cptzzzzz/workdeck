package hub

import (
	"context"
	"database/sql"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"workdeck/internal/protocol"
)

const sshFrameLimit = 64 << 10

type sshConnection struct {
	id, nodeID, clientID string
	agent                *agentConn
	ctx                  context.Context
	cancel               context.CancelFunc
}

type sshPending struct {
	conn    *sshConnection
	ch      chan *protocol.Socket
	expires time.Time
}

func (h *Hub) cancelSSHConnectionsLocked(match func(*sshConnection) bool) {
	for _, c := range h.sshConnections {
		if match(c) {
			c.cancel()
		}
	}
}

func (h *Hub) createSSHClient(w http.ResponseWriter, r *http.Request, l login) {
	var in struct {
		Name   string `json:"name"`
		NodeID string `json:"node_id"`
	}
	if !decode(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if len(in.Name) < 1 || len(in.Name) > 100 || (in.NodeID != "*" && validateID(in.NodeID) != nil) {
		failure(w, 400, "invalid client name or node scope")
		return
	}
	h.authMu.Lock()
	defer h.authMu.Unlock()
	if !h.loginAlive(l.Hash) {
		failure(w, 401, "login expired")
		return
	}
	if in.NodeID != "*" {
		var exists int
		if h.store.db.QueryRow("SELECT 1 FROM nodes WHERE id=? AND revoked=0", in.NodeID).Scan(&exists) != nil {
			failure(w, 404, "node not found")
			return
		}
	}
	id, token, created := randomID(), randomID(), time.Now().Unix()
	expires := created + int64((30 * 24 * time.Hour).Seconds())
	if _, err := h.store.db.Exec("INSERT INTO ssh_clients(id,hash,name,node_id,created,expires) VALUES(?,?,?,?,?,?)", id, digest(token), in.Name, in.NodeID, created, expires); err != nil {
		failure(w, 500, "could not create SSH client")
		return
	}
	respond(w, 200, map[string]any{"id": id, "token": token, "expires": expires})
}

func (h *Hub) listSSHClients(w http.ResponseWriter, r *http.Request, l login) {
	rows, err := h.store.db.Query("SELECT id,name,node_id,created,expires FROM ssh_clients ORDER BY created DESC")
	if err != nil {
		failure(w, 500, "could not list SSH clients")
		return
	}
	defer rows.Close()
	clients := []map[string]any{}
	for rows.Next() {
		var id, name, node string
		var created, expires int64
		if rows.Scan(&id, &name, &node, &created, &expires) != nil {
			failure(w, 500, "could not read SSH clients")
			return
		}
		clients = append(clients, map[string]any{"id": id, "name": name, "node_id": node, "created": created, "expires": expires})
	}
	if rows.Err() != nil {
		failure(w, 500, "could not read SSH clients")
		return
	}
	respond(w, 200, map[string]any{"clients": clients})
}

func (h *Hub) deleteSSHClient(w http.ResponseWriter, r *http.Request, l login) {
	id := r.PathValue("id")
	h.authMu.Lock()
	defer h.authMu.Unlock()
	res, err := h.store.db.Exec("DELETE FROM ssh_clients WHERE id=?", id)
	if err != nil {
		failure(w, 500, "could not revoke SSH client")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		failure(w, 404, "client not found")
		return
	}
	h.mu.Lock()
	h.cancelSSHConnectionsLocked(func(c *sshConnection) bool { return c.clientID == id })
	h.mu.Unlock()
	respond(w, 200, map[string]bool{"ok": true})
}

func (h *Hub) sshClient(r *http.Request) (id, scope string, ok bool) {
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "Bearer ") || validateID(strings.TrimPrefix(auth, "Bearer ")) != nil {
		return "", "", false
	}
	err := h.store.db.QueryRow("SELECT id,node_id FROM ssh_clients WHERE hash=? AND expires>?", digest(strings.TrimPrefix(auth, "Bearer ")), time.Now().Unix()).Scan(&id, &scope)
	return id, scope, err == nil
}

func (h *Hub) revokeOwnSSHClient(w http.ResponseWriter, r *http.Request) {
	h.authMu.Lock()
	defer h.authMu.Unlock()
	id, _, ok := h.sshClient(r)
	if !ok {
		failure(w, 401, "invalid SSH client")
		return
	}
	if _, err := h.store.db.Exec("DELETE FROM ssh_clients WHERE id=?", id); err != nil {
		failure(w, 500, "could not revoke SSH client")
		return
	}
	h.mu.Lock()
	h.cancelSSHConnectionsLocked(func(c *sshConnection) bool { return c.clientID == id })
	h.mu.Unlock()
	respond(w, 200, map[string]bool{"ok": true})
}

func (h *Hub) sshTerminals(w http.ResponseWriter, r *http.Request) {
	_, scope, ok := h.sshClient(r)
	if !ok {
		failure(w, 401, "invalid SSH client")
		return
	}
	rows, err := h.store.db.Query("SELECT t.id,t.node_id,n.name,t.name,t.cwd,t.observed_state,t.kind FROM terminals t JOIN nodes n ON n.id=t.node_id WHERE n.revoked=0 AND (?='*' OR t.node_id=?) ORDER BY t.created_at", scope, scope)
	if err != nil {
		failure(w, 500, "could not list terminals")
		return
	}
	defer rows.Close()
	type terminal struct {
		ID       string `json:"id"`
		NodeID   string `json:"node_id"`
		NodeName string `json:"node_name"`
		Name     string `json:"name"`
		Cwd      string `json:"cwd"`
		State    string `json:"state"`
		Kind     string `json:"kind"`
	}
	items := []terminal{}
	for rows.Next() {
		var t terminal
		if rows.Scan(&t.ID, &t.NodeID, &t.NodeName, &t.Name, &t.Cwd, &t.State, &t.Kind) != nil {
			failure(w, 500, "could not read terminals")
			return
		}
		items = append(items, t)
	}
	if rows.Err() != nil {
		failure(w, 500, "could not read terminals")
		return
	}
	respond(w, 200, map[string]any{"terminals": items})
}

func (h *Hub) sshDeleteTerminal(w http.ResponseWriter, r *http.Request) {
	h.authMu.Lock()
	defer h.authMu.Unlock()
	_, scope, ok := h.sshClient(r)
	if !ok {
		failure(w, 401, "invalid SSH client")
		return
	}
	id := r.PathValue("id")
	if validateID(id) != nil {
		failure(w, 400, "invalid terminal ID")
		return
	}
	t, err := h.store.terminal(id)
	if err == sql.ErrNoRows || (err == nil && scope != "*" && scope != t.NodeID) {
		failure(w, 404, "terminal not found")
		return
	}
	if err != nil {
		failure(w, 500, "could not read terminal")
		return
	}
	h.closeTerminal(w, r, login{})
}

func (h *Hub) sshNodes(w http.ResponseWriter, r *http.Request) {
	_, scope, ok := h.sshClient(r)
	if !ok {
		failure(w, 401, "invalid SSH client")
		return
	}
	rows, err := h.store.db.Query("SELECT id,name,run_user,capabilities,public_key FROM nodes WHERE revoked=0 AND (?='*' OR id=?) ORDER BY name", scope, scope)
	if err != nil {
		failure(w, 500, "could not list nodes")
		return
	}
	defer rows.Close()
	type node struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		User      string `json:"user"`
		PublicKey string `json:"public_key"`
		Online    bool   `json:"online"`
		Enabled   bool   `json:"ssh_enabled"`
	}
	var nodes []node
	for rows.Next() {
		var n node
		var caps string
		if rows.Scan(&n.ID, &n.Name, &n.User, &caps, &n.PublicKey) != nil {
			failure(w, 500, "could not read nodes")
			return
		}
		n.Enabled = strings.Contains(caps, `"ssh-v1"`)
		h.mu.Lock()
		n.Online = h.agents[n.ID] != nil
		h.mu.Unlock()
		nodes = append(nodes, n)
	}
	if nodes == nil {
		nodes = []node{}
	}
	if rows.Err() != nil {
		failure(w, 500, "could not read nodes")
		return
	}
	respond(w, 200, map[string]any{"nodes": nodes})
}

func (h *Hub) sshClientSocket(w http.ResponseWriter, r *http.Request) {
	h.authMu.Lock()
	client, scope, ok := h.sshClient(r)
	nodeID := r.PathValue("id")
	if !ok {
		h.authMu.Unlock()
		failure(w, 401, "invalid SSH client")
		return
	}
	if validateID(nodeID) != nil || (scope != "*" && scope != nodeID) {
		h.authMu.Unlock()
		failure(w, 403, "node not allowed")
		return
	}
	var caps string
	err := h.store.db.QueryRow("SELECT capabilities FROM nodes WHERE id=? AND revoked=0", nodeID).Scan(&caps)
	if err == sql.ErrNoRows {
		h.authMu.Unlock()
		failure(w, 404, "node not found")
		return
	}
	if err != nil || !strings.Contains(caps, `"ssh-v1"`) {
		h.authMu.Unlock()
		failure(w, 409, "SSH is not enabled on this node")
		return
	}
	h.mu.Lock()
	agent := h.agents[nodeID]
	if agent == nil || len(h.sshConnections) >= 512 {
		h.mu.Unlock()
		h.authMu.Unlock()
		failure(w, 409, "node offline or connection limit reached")
		return
	}
	if h.sshConnections == nil {
		h.sshConnections = map[string]*sshConnection{}
	}
	if h.sshPending == nil {
		h.sshPending = map[string]*sshPending{}
	}
	ctx, cancel := context.WithCancel(r.Context())
	c := &sshConnection{id: randomID(), nodeID: nodeID, clientID: client, agent: agent, ctx: ctx, cancel: cancel}
	token := randomID()
	pending := &sshPending{conn: c, ch: make(chan *protocol.Socket, 1), expires: time.Now().Add(15 * time.Second)}
	h.sshConnections[c.id] = c
	h.sshPending[digest(token)] = pending
	h.mu.Unlock()
	h.authMu.Unlock()
	log.Printf("ssh connection opened: client=%s node=%s connection=%s", client, nodeID, c.id)
	defer func() {
		log.Printf("ssh connection closed: client=%s node=%s connection=%s", client, nodeID, c.id)
		cancel()
		h.mu.Lock()
		delete(h.sshConnections, c.id)
		delete(h.sshPending, digest(token))
		h.mu.Unlock()
	}()
	ws, err := (&websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return r.Header.Get("Origin") == "" }}).Upgrade(w, r, nil)
	if err != nil {
		return
	}
	clientSocket := &protocol.Socket{Conn: ws}
	defer clientSocket.Close()
	clientSocket.SetReadLiveness(sshFrameLimit)
	go func() { <-ctx.Done(); clientSocket.Close() }()
	if agent.socket.JSON(protocol.Message{Type: "ssh.attach", Ticket: token}) != nil {
		return
	}
	var node *protocol.Socket
	select {
	case node = <-pending.ch:
	case <-ctx.Done():
		return
	case <-time.After(15 * time.Second):
		return
	}
	defer node.Close()
	go func() { <-ctx.Done(); node.Close() }()
	done := make(chan struct{})
	defer close(done)
	go clientSocket.Heartbeat(done)
	go node.Heartbeat(done)
	errs := make(chan struct{}, 2)
	forward := func(from, to *protocol.Socket) {
		defer func() { errs <- struct{}{} }()
		for {
			kind, b, err := from.Conn.ReadMessage()
			if err != nil || kind != websocket.BinaryMessage || len(b) > sshFrameLimit || ctx.Err() != nil {
				return
			}
			if to.Write(kind, b) != nil {
				return
			}
		}
	}
	go forward(clientSocket, node)
	go forward(node, clientSocket)
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-errs:
			return
		case <-ticker.C:
			var found int
			err := h.store.db.QueryRow("SELECT 1 FROM ssh_clients WHERE id=? AND expires>?", client, time.Now().Unix()).Scan(&found)
			h.mu.Lock()
			current := h.agents[nodeID] == agent
			h.mu.Unlock()
			if err != nil || !current {
				return
			}
		}
	}
}

func (h *Hub) sshAgentSocket(w http.ResponseWriter, r *http.Request) {
	node, ok := h.agentIdentity(r)
	if !ok {
		failure(w, 401, "node authentication failed")
		return
	}
	token := r.Header.Get("X-Workdeck-Ticket")
	if validateID(token) != nil {
		failure(w, 403, "invalid ticket")
		return
	}
	h.mu.Lock()
	p := h.sshPending[digest(token)]
	delete(h.sshPending, digest(token))
	if p == nil || p.conn.nodeID != node || h.agents[node] != p.conn.agent || !p.expires.After(time.Now()) || p.conn.ctx.Err() != nil {
		h.mu.Unlock()
		failure(w, 403, "expired ticket")
		return
	}
	h.mu.Unlock()
	ws, err := (&websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return r.Header.Get("Origin") == "" }}).Upgrade(w, r, nil)
	if err != nil {
		return
	}
	s := &protocol.Socket{Conn: ws}
	s.SetReadLiveness(sshFrameLimit)
	select {
	case p.ch <- s:
	case <-p.conn.ctx.Done():
		s.Close()
	}
}
