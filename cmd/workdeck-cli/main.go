package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/crypto/ssh"
	"golang.org/x/term"
	"workdeck/internal/sshstream"
)

type credentials struct {
	Hub   string `json:"hub"`
	Token string `json:"token"`
	ID    string `json:"id"`
}
type node struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	User      string `json:"user"`
	PublicKey string `json:"public_key"`
	Online    bool   `json:"online"`
	Enabled   bool   `json:"ssh_enabled"`
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "workdeck:", err)
		os.Exit(1)
	}
}
func dir() (string, error) {
	p, e := os.UserConfigDir()
	if e != nil {
		return "", e
	}
	return filepath.Join(p, "workdeck"), nil
}
func client() *http.Client {
	return &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
func validHub(raw string) (string, error) {
	u, e := url.Parse(raw)
	if e != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", errors.New("invalid Hub URL")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost")) {
		return "", errors.New("Hub URL must use HTTPS")
	}
	return strings.TrimRight(raw, "/"), nil
}
func save(c credentials) error {
	d, e := dir()
	if e != nil {
		return e
	}
	if e = os.MkdirAll(d, 0700); e != nil {
		return e
	}
	b, e := json.Marshal(c)
	if e != nil {
		return e
	}
	b, e = protect(b)
	if e != nil {
		return e
	}
	f, e := os.CreateTemp(d, ".credential-*")
	if e != nil {
		return e
	}
	name := f.Name()
	defer os.Remove(name)
	if e = f.Chmod(0600); e == nil {
		_, e = f.Write(b)
	}
	if e == nil {
		e = f.Sync()
	}
	if x := f.Close(); e == nil {
		e = x
	}
	if e != nil {
		return e
	}
	return os.Rename(name, filepath.Join(d, "credentials"))
}
func load() (credentials, error) {
	var c credentials
	d, e := dir()
	if e != nil {
		return c, e
	}
	b, e := os.ReadFile(filepath.Join(d, "credentials"))
	if e != nil {
		return c, fmt.Errorf("login first: %w", e)
	}
	b, e = unprotect(b)
	if e != nil {
		return c, e
	}
	e = json.Unmarshal(b, &c)
	if e != nil {
		return c, e
	}
	_, e = validHub(c.Hub)
	if e != nil || len(c.Token) != 48 {
		return credentials{}, errors.New("invalid saved credentials")
	}
	return c, nil
}
func request(c *http.Client, method, endpoint string, body any, headers http.Header, out any) error {
	var input io.Reader
	if body != nil {
		b, e := json.Marshal(body)
		if e != nil {
			return e
		}
		input = bytes.NewReader(b)
	}
	r, e := http.NewRequest(method, endpoint, input)
	if e != nil {
		return e
	}
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		r.Header[k] = v
	}
	res, e := c.Do(r)
	if e != nil {
		return e
	}
	defer res.Body.Close()
	data, e := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if e != nil {
		return e
	}
	if res.StatusCode != 200 {
		var v map[string]string
		_ = json.Unmarshal(data, &v)
		return fmt.Errorf("HTTP %d: %s", res.StatusCode, v["error"])
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}
func bearer(c credentials) http.Header {
	h := make(http.Header)
	h.Set("Authorization", "Bearer "+c.Token)
	return h
}
func login(args []string) error {
	if len(args) < 1 || len(args) > 2 {
		return errors.New("usage: workdeck-cli login HUB_URL [NODE_ID]")
	}
	if d, err := dir(); err == nil {
		if _, err := os.Stat(filepath.Join(d, "credentials")); err == nil {
			return errors.New("already logged in; run logout first")
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	hub, e := validHub(args[0])
	if e != nil {
		return e
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return errors.New("login requires an interactive terminal")
	}
	fmt.Fprint(os.Stderr, "Workdeck username: ")
	var username string
	if _, e = fmt.Fscanln(os.Stdin, &username); e != nil {
		return e
	}
	fmt.Fprint(os.Stderr, "Workdeck password: ")
	password, e := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	if e != nil {
		return e
	}
	defer func() {
		for i := range password {
			password[i] = 0
		}
	}()
	jar, _ := cookiejar.New(nil)
	cl := client()
	cl.Jar = jar
	var result struct {
		CSRF string `json:"csrf"`
	}
	if e = request(cl, "POST", hub+"/api/login", map[string]string{"username": username, "password": string(password)}, nil, &result); e != nil {
		return e
	}
	headers := http.Header{"X-Workdeck-CSRF": []string{result.CSRF}}
	defer request(cl, "POST", hub+"/api/logout", map[string]any{}, headers, nil)
	name, _ := os.Hostname()
	scope := "*"
	if len(args) == 2 {
		scope = args[1]
	}
	var grant struct {
		ID      string `json:"id"`
		Token   string `json:"token"`
		Expires int64  `json:"expires"`
	}
	if e = request(cl, "POST", hub+"/api/ssh/clients", map[string]string{"name": name, "node_id": scope}, headers, &grant); e != nil {
		return e
	}
	c := credentials{Hub: hub, Token: grant.Token, ID: grant.ID}
	if e = save(c); e != nil {
		_ = request(cl, "DELETE", hub+"/api/ssh/client", nil, bearer(c), nil)
		return e
	}
	fmt.Fprintf(os.Stderr, "Workdeck SSH client authorized until %s.\n", time.Unix(grant.Expires, 0).Format(time.RFC3339))
	return nil
}
func nodes(c credentials) ([]node, error) {
	var result struct {
		Nodes []node `json:"nodes"`
	}
	e := request(client(), "GET", c.Hub+"/api/ssh/nodes", nil, bearer(c), &result)
	return result.Nodes, e
}
func proxy(c credentials, id string) error {
	if !regexp.MustCompile(`^[0-9a-f]{48}$`).MatchString(id) {
		return errors.New("invalid node ID")
	}
	u := "ws" + strings.TrimPrefix(c.Hub, "http") + "/api/ssh/nodes/" + id + "/connect"
	d := websocket.Dialer{HandshakeTimeout: 15 * time.Second, Proxy: http.ProxyFromEnvironment}
	ws, res, e := d.Dial(u, bearer(c))
	if e != nil {
		if res != nil {
			res.Body.Close()
			return fmt.Errorf("connect: HTTP %d", res.StatusCode)
		}
		return e
	}
	defer ws.Close()
	ws.SetReadLimit(64 << 10)
	_ = ws.SetReadDeadline(time.Now().Add(65 * time.Second))
	ws.SetPongHandler(func(string) error { return ws.SetReadDeadline(time.Now().Add(65 * time.Second)) })
	done := make(chan struct{})
	defer close(done)
	go func() {
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				if ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)) != nil {
					_ = ws.Close()
					return
				}
			}
		}
	}()
	stream := &sshstream.Conn{Socket: ws}
	errch := make(chan error, 2)
	go func() { _, e := io.Copy(stream, os.Stdin); errch <- e }()
	go func() { _, e := io.Copy(os.Stdout, stream); errch <- e }()
	return <-errch
}
func writeFile(path string, b []byte) error {
	f, e := os.CreateTemp(filepath.Dir(path), ".config-*")
	if e != nil {
		return e
	}
	name := f.Name()
	defer os.Remove(name)
	if e = f.Chmod(0600); e == nil {
		_, e = f.Write(b)
	}
	if e == nil {
		e = f.Sync()
	}
	if x := f.Close(); e == nil {
		e = x
	}
	if e != nil {
		return e
	}
	return os.Rename(name, path)
}

var safeName = regexp.MustCompile(`^[a-zA-Z0-9_.-]+$`)

func config(c credentials) error {
	ns, e := nodes(c)
	if e != nil {
		return e
	}
	d, e := dir()
	if e != nil {
		return e
	}
	if e = os.MkdirAll(d, 0700); e != nil {
		return e
	}
	exe, e := os.Executable()
	if e != nil {
		return e
	}
	if strings.ContainsAny(exe, "\r\n\"") || strings.ContainsAny(d, "\r\n\"") {
		return errors.New("unsupported path")
	}
	known := filepath.Join(d, "known_hosts")
	var config, hosts strings.Builder
	names := map[string]int{}
	for _, n := range ns {
		names[strings.ToLower(n.Name)]++
	}
	for _, n := range ns {
		if !n.Enabled || n.User == "" || !safeName.MatchString(n.User) || !regexp.MustCompile(`^[0-9a-f]{48}$`).MatchString(n.ID) {
			continue
		}
		pub, e := base64.StdEncoding.DecodeString(n.PublicKey)
		if e != nil || len(pub) != ed25519.PublicKeySize {
			return errors.New("invalid node public key")
		}
		key, e := ssh.NewPublicKey(ed25519.PublicKey(pub))
		if e != nil {
			return e
		}
		alias := "workdeck-" + n.ID
		fmt.Fprintf(&hosts, "%s %s", alias, ssh.MarshalAuthorizedKey(key))
		aliases := "wd-" + n.ID
		if safeName.MatchString(n.Name) && names[strings.ToLower(n.Name)] == 1 {
			aliases += " wd-" + n.Name
		}
		fmt.Fprintf(&config, "Host %s\n  HostName %s\n  User %s\n  HostKeyAlias %s\n  UserKnownHostsFile \"%s\"\n  StrictHostKeyChecking yes\n  IdentityAgent none\n  PreferredAuthentications none\n  ProxyCommand \"%s\" proxy %s\n\n", aliases, n.ID, n.User, alias, known, exe, n.ID)
	}
	if e = writeFile(known, []byte(hosts.String())); e != nil {
		return e
	}
	path := filepath.Join(d, "ssh_config")
	if e = writeFile(path, []byte(config.String())); e != nil {
		return e
	}
	fmt.Println(path)
	return nil
}
func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: workdeck-cli login|nodes|terminals|terminal-delete|config|proxy|logout")
	}
	if args[0] == "login" {
		return login(args[1:])
	}
	c, e := load()
	if e != nil {
		return e
	}
	switch args[0] {
	case "nodes":
		ns, e := nodes(c)
		if e != nil {
			return e
		}
		for _, n := range ns {
			fmt.Printf("%s\t%s\t%s\tonline=%t\tssh=%t\n", n.ID, n.Name, n.User, n.Online, n.Enabled)
		}
		return nil
	case "terminals":
		if len(args) != 1 {
			return errors.New("usage: workdeck-cli terminals")
		}
		var result struct {
			Terminals []struct {
				ID       string `json:"id"`
				NodeName string `json:"node_name"`
				Name     string `json:"name"`
				Kind     string `json:"kind"`
				State    string `json:"state"`
				Cwd      string `json:"cwd"`
			} `json:"terminals"`
		}
		if e := request(client(), "GET", c.Hub+"/api/ssh/terminals", nil, bearer(c), &result); e != nil {
			return e
		}
		for _, t := range result.Terminals {
			fmt.Printf("%s\t%s\t%s\t%s\t%s\t%s\n", t.ID, t.NodeName, t.Name, t.Kind, t.State, t.Cwd)
		}
		return nil
	case "terminal-delete":
		if len(args) != 3 || args[2] != "--yes" || !regexp.MustCompile(`^[0-9a-f]{48}$`).MatchString(args[1]) {
			return errors.New("usage: workdeck-cli terminal-delete TERMINAL_ID --yes")
		}
		if e := request(client(), "DELETE", c.Hub+"/api/ssh/terminals/"+args[1], nil, bearer(c), nil); e != nil {
			return e
		}
		fmt.Println("terminal deleted")
		return nil
	case "config":
		return config(c)
	case "proxy":
		if len(args) != 2 {
			return errors.New("usage: workdeck-cli proxy NODE_ID")
		}
		return proxy(c, args[1])
	case "logout":
		if e = request(client(), "DELETE", c.Hub+"/api/ssh/client", nil, bearer(c), nil); e != nil && !strings.HasPrefix(e.Error(), "HTTP 401:") {
			return e
		}
		d, e := dir()
		if e != nil {
			return e
		}
		return os.Remove(filepath.Join(d, "credentials"))
	default:
		return errors.New("unknown command")
	}
}
