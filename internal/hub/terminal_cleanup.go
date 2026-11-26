package hub

import (
	"context"
	"slices"
	"time"

	"workdeck/internal/protocol"
)

func (h *Hub) disconnectDeletedTerminal(id string) {
	h.closeTerminalAttachments(id)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cancelFileConnectionsLocked(func(c *fileConnection) bool { return c.terminalID == id })
	h.removeFileTicketsLocked(func(t *fileBrowserTicket) bool { return t.terminalID == id })
	for key, p := range h.pending {
		if p.terminalID == id {
			delete(h.pending, key)
		}
	}
	delete(h.controllers, id)
}

// Only a purge-capable Agent may acknowledge erasure. Retry on its next
// inventory if a process, file worker, or control connection was unavailable.
func (h *Hub) scheduleTerminalCleanup(node string) {
	h.mu.Lock()
	if h.cleanupRunning == nil {
		h.cleanupRunning = map[string]bool{}
	}
	if h.cleanupRunning[node] {
		h.mu.Unlock()
		return
	}
	h.cleanupRunning[node] = true
	h.mu.Unlock()
	go func() {
		defer func() { h.mu.Lock(); delete(h.cleanupRunning, node); h.mu.Unlock() }()
		ids, err := h.pendingTerminalCleanup(node)
		if err != nil {
			return
		}
		for _, id := range ids {
			result, err := h.command(context.Background(), node, protocol.Message{Type: "purge", TerminalID: id})
			if err != nil {
				return
			}
			if result.Error != "" || result.Session == nil || result.Session.State != "closed" || result.Session.ID != id {
				continue
			}
			_, err = h.store.db.Exec("DELETE FROM terminal_cleanup WHERE node_id=? AND id=?", node, id)
			if err != nil {
				return
			}
		}
	}()
}

// A revoked identity with queued deletions can receive only its own purge IDs.
// This connection never receives a transport hint, a terminal attachment or a
// file lease. No messages from it enter the normal control dispatcher.
func (h *Hub) finishRevokedCleanup(node string, socket *protocol.Socket) {
	expire := time.AfterFunc(45*time.Second, socket.Close)
	defer expire.Stop()
	var msg protocol.Message
	for {
		msg = protocol.Message{}
		if err := socket.Conn.ReadJSON(&msg); err != nil {
			return
		}
		if msg.Type == "inventory" {
			break
		}
	}
	if !slices.Contains(msg.Capabilities, "terminal-purge-v1") {
		return
	}
	ids, err := h.pendingTerminalCleanup(node)
	if err != nil {
		return
	}
	for _, id := range ids {
		request := randomID()
		if err := socket.JSON(protocol.Message{Type: "purge", TerminalID: id, RequestID: request}); err != nil {
			return
		}
		for {
			msg = protocol.Message{}
			if err := socket.Conn.ReadJSON(&msg); err != nil {
				return
			}
			if msg.Type == "result" && msg.RequestID == request {
				break
			}
		}
		if msg.Error != "" || msg.Session == nil || msg.Session.ID != id || msg.Session.State != "closed" {
			continue
		}
		if _, err := h.store.db.Exec("DELETE FROM terminal_cleanup WHERE node_id=? AND id=?", node, id); err != nil {
			return
		}
		expire.Reset(45 * time.Second)
	}
}

func (h *Hub) pendingTerminalCleanup(node string) ([]string, error) {
	rows, err := h.store.db.Query("SELECT id FROM terminal_cleanup WHERE node_id=? ORDER BY rowid", node)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
