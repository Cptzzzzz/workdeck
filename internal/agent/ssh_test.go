package agent

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"workdeck/internal/protocol"
	"workdeck/internal/sshstream"
)

func TestSSHExecAndSFTP(t *testing.T) {
	pub, key, e := ed25519.GenerateKey(rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	socketCh := make(chan *websocket.Conn, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s, e := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if e == nil {
			socketCh <- s
		}
	}))
	defer server.Close()
	account, e := serviceUser()
	if e != nil {
		t.Fatal(e)
	}
	a := &Agent{identity: Identity{Hub: server.URL, NodeID: "0123456789abcdef0123456789abcdef0123456789abcdef"}, key: key, sessions: &Sessions{shell: "/bin/sh"}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- a.attachSSH(ctx, protocol.Message{Ticket: "abcdef0123456789abcdef0123456789abcdef0123456789"})
	}()
	var ws *websocket.Conn
	select {
	case ws = <-socketCh:
	case <-time.After(5 * time.Second):
		t.Fatal("agent did not connect")
	}
	defer ws.Close()
	pubkey, e := ssh.NewPublicKey(pub)
	if e != nil {
		t.Fatal(e)
	}
	cc, ch, requests, e := ssh.NewClientConn(&sshstream.Conn{Socket: ws}, "test", &ssh.ClientConfig{User: account.Username, HostKeyCallback: ssh.FixedHostKey(pubkey), Timeout: 5 * time.Second})
	if e != nil {
		t.Fatal(e)
	}
	client := ssh.NewClient(cc, ch, requests)
	defer client.Close()
	session, e := client.NewSession()
	if e != nil {
		t.Fatal(e)
	}
	var stdout, stderr bytes.Buffer
	session.Stdout = &stdout
	session.Stderr = &stderr
	e = session.Run("printf out; printf err >&2; exit 7")
	var ex *ssh.ExitError
	if !errors.As(e, &ex) || ex.ExitStatus() != 7 || stdout.String() != "out" || stderr.String() != "err" {
		t.Fatalf("execution result %v %q %q", e, stdout.String(), stderr.String())
	}
	ptySession, e := client.NewSession()
	if e != nil {
		t.Fatal(e)
	}
	if e = ptySession.RequestPty("xterm", 24, 80, ssh.TerminalModes{}); e != nil {
		t.Fatal(e)
	}
	ptyOutput, e := ptySession.Output("stty size; printf pty-ok")
	if e != nil || !strings.Contains(string(ptyOutput), "24 80") || !strings.Contains(string(ptyOutput), "pty-ok") {
		t.Fatalf("PTY: %v %q", e, ptyOutput)
	}
	defaultPTY, e := client.NewSession()
	if e != nil {
		t.Fatal(e)
	}
	if e = defaultPTY.RequestPty("", 0, 0, ssh.TerminalModes{}); e != nil {
		t.Fatal(e)
	}
	defaultOutput, e := defaultPTY.Output("stty size; printf ' %s' \"$TERM\"")
	if e != nil || !strings.Contains(string(defaultOutput), "24 80") || !strings.Contains(string(defaultOutput), "xterm") {
		t.Fatalf("default PTY: %v %q", e, defaultOutput)
	}
	sf, e := sftp.NewClient(client)
	if e != nil {
		t.Fatal(e)
	}
	defer sf.Close()
	path := filepath.Join(t.TempDir(), "transfer.bin")
	data := []byte{0, 1, 2, 255, 0, 5}
	f, e := sf.Create(path)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.Write(data); e != nil {
		t.Fatal(e)
	}
	if e = f.Close(); e != nil {
		t.Fatal(e)
	}
	actual, e := os.ReadFile(path)
	if e != nil || !bytes.Equal(actual, data) {
		t.Fatal(e, actual)
	}
	if e = client.Close(); e != nil && e != io.EOF {
		t.Fatal(e)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("agent did not stop")
	}
}

func TestOpenSSHWithWorkdeckProxy(t *testing.T) {
	cli := os.Getenv("WORKDECK_TEST_CLI")
	if cli == "" {
		t.Skip("set WORKDECK_TEST_CLI to the Linux CLI binary")
	}
	if _, e := exec.LookPath("ssh"); e != nil {
		t.Skip("OpenSSH unavailable")
	}
	pub, key, e := ed25519.GenerateKey(rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	account, e := serviceUser()
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	id := "0123456789abcdef0123456789abcdef0123456789abcdef"
	token := "abcdef0123456789abcdef0123456789abcdef0123456789"
	peer := make(chan *websocket.Conn, 1)
	var a *Agent
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/agent/ssh":
			ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
			if err == nil {
				peer <- ws
			}
		case "/api/ssh/nodes/" + id + "/connect":
			if r.Header.Get("Authorization") != "Bearer "+token {
				http.Error(w, "unauthorized", 401)
				return
			}
			ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer ws.Close()
			go a.attachSSH(ctx, protocol.Message{Ticket: token})
			var node *websocket.Conn
			select {
			case node = <-peer:
			case <-time.After(5 * time.Second):
				return
			}
			defer node.Close()
			done := make(chan struct{}, 2)
			pump := func(from, to *websocket.Conn) {
				defer func() { done <- struct{}{} }()
				for {
					k, b, e := from.ReadMessage()
					if e != nil {
						return
					}
					if to.WriteMessage(k, b) != nil {
						return
					}
				}
			}
			go pump(ws, node)
			go pump(node, ws)
			<-done
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	a = &Agent{identity: Identity{Hub: server.URL, NodeID: id}, key: key, sessions: &Sessions{shell: "/bin/sh"}}
	dir := t.TempDir()
	d := filepath.Join(dir, "workdeck")
	if e = os.MkdirAll(d, 0700); e != nil {
		t.Fatal(e)
	}
	creds, _ := json.Marshal(map[string]string{"hub": server.URL, "token": token, "id": id})
	if e = os.WriteFile(filepath.Join(d, "credentials"), creds, 0600); e != nil {
		t.Fatal(e)
	}
	pubkey, e := ssh.NewPublicKey(pub)
	if e != nil {
		t.Fatal(e)
	}
	known := filepath.Join(dir, "known_hosts")
	if e = os.WriteFile(known, append([]byte("fixture "), ssh.MarshalAuthorizedKey(pubkey)...), 0600); e != nil {
		t.Fatal(e)
	}
	cmd := exec.Command("ssh", "-F", "/dev/null", "-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile="+known, "-o", "HostKeyAlias=fixture", "-o", "IdentityAgent=none", "-o", "PreferredAuthentications=none", "-o", "ProxyCommand="+cli+" proxy "+id, account.Username+"@fixture", "printf open-ssh-ok")
	cmd.Env = append(os.Environ(), "XDG_CONFIG_HOME="+dir)
	output, e := cmd.CombinedOutput()
	if e != nil || strings.TrimSpace(string(output)) != "open-ssh-ok" {
		t.Fatalf("OpenSSH: %v %s", e, output)
	}
	if _, err := exec.LookPath("scp"); err != nil {
		t.Skip("scp unavailable")
	}
	source := filepath.Join(dir, "source.bin")
	target := filepath.Join(dir, "target.bin")
	payload := []byte{0, 12, 255, 65, 0, 43}
	if e = os.WriteFile(source, payload, 0600); e != nil {
		t.Fatal(e)
	}
	copyCmd := exec.Command("scp", "-v", "-F", "/dev/null", "-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile="+known, "-o", "HostKeyAlias=fixture", "-o", "IdentityAgent=none", "-o", "PreferredAuthentications=none", "-o", "ProxyCommand="+cli+" proxy "+id, source, account.Username+"@fixture:"+target)
	copyCmd.Env = append(os.Environ(), "XDG_CONFIG_HOME="+dir)
	if output, e = copyCmd.CombinedOutput(); e != nil {
		t.Fatalf("scp: %v %s", e, output)
	}
	actual, e := os.ReadFile(target)
	if e != nil || !bytes.Equal(actual, payload) {
		t.Fatalf("scp content: %v", e)
	}
}
