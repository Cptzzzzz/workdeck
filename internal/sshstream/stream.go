// Package sshstream adapts an authenticated binary WebSocket to an SSH byte stream.
package sshstream

import (
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

type Conn struct {
	Socket  *websocket.Conn
	writeMu sync.Mutex
	readMu  sync.Mutex
	remain  []byte
}

func (c *Conn) Read(p []byte) (int, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()
	for len(c.remain) == 0 {
		kind, b, err := c.Socket.ReadMessage()
		if err != nil {
			return 0, err
		}
		if kind != websocket.BinaryMessage {
			return 0, errors.New("unexpected stream frame")
		}
		c.remain = b
	}
	n := copy(p, c.remain)
	c.remain = c.remain[n:]
	return n, nil
}
func (c *Conn) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		n := len(p)
		if n > 32<<10 {
			n = 32 << 10
		}
		c.writeMu.Lock()
		_ = c.Socket.SetWriteDeadline(time.Now().Add(12 * time.Second))
		err := c.Socket.WriteMessage(websocket.BinaryMessage, p[:n])
		c.writeMu.Unlock()
		if err != nil {
			return written, err
		}
		written += n
		p = p[n:]
	}
	return written, nil
}
func (c *Conn) Close() error         { return c.Socket.Close() }
func (c *Conn) LocalAddr() net.Addr  { return c.Socket.LocalAddr() }
func (c *Conn) RemoteAddr() net.Addr { return c.Socket.RemoteAddr() }

// Liveness is handled by WebSocket ping/pong. SSH sets no additional deadlines.
func (c *Conn) SetDeadline(t time.Time) error {
	if !t.IsZero() {
		return errors.New("stream deadlines unsupported")
	}
	return nil
}
func (c *Conn) SetReadDeadline(t time.Time) error  { return c.SetDeadline(t) }
func (c *Conn) SetWriteDeadline(t time.Time) error { return c.SetDeadline(t) }

var _ net.Conn = (*Conn)(nil)
var _ io.ReadWriteCloser = (*Conn)(nil)
