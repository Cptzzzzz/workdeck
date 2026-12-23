package hub

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"workdeck/internal/protocol"
)

type Config struct {
	Addr, PublicURL, DataDir, AssetsDir, AdminUser, PasswordFile, TrustedProxyCIDR string
	LegacyOrigin                                                                   string
	SessionTTL                                                                     time.Duration
}
type attempt struct {
	Since time.Time
	Count int
}
type agentConn struct {
	socket *protocol.Socket
	nodeID string
	warm   []*warmSocket
	done   <-chan struct{}
}
type pending struct {
	nodeID, terminalID string
	ch                 chan *protocol.Socket
	expires            time.Time
}
type attachment struct {
	done                              <-chan struct{}
	testProbes                        map[string]chan protocol.Frame
	id, terminalID, nodeID, loginHash string
	browser                           browserPeer
	agent                             *protocol.Socket
	readonly                          bool
	windows                           bool
	cancel                            context.CancelFunc
}
type waiter struct {
	nodeID string
	ch     chan protocol.Message
}
type Hub struct {
	accountBindingsMu   sync.Mutex
	quotaMu             sync.Mutex
	quotaBusy           map[string]*quotaRead
	browserStreams      map[string]*streamBrowser
	cfg                 Config
	store               *Store
	mu                  sync.Mutex
	authMu              sync.Mutex
	nodeMu              sync.RWMutex
	agents              map[string]*agentConn
	requests            map[string]waiter
	pending             map[string]*pending
	attachments         map[string]*attachment
	controllers         map[string]string
	attempts            map[string]attempt
	nonces              map[string]time.Time
	dummyHash           []byte
	workspaceLocks      [64]sync.Mutex
	feishuMu            sync.Mutex
	feishuHTTP          *http.Client
	feishuToken         feishuTokenCache
	cleanupRunning      map[string]bool
	workspaceRecovering map[string]bool
	fileTickets         map[string]*fileBrowserTicket
	downloadResumes     map[string]*fileBrowserTicket
	filePending         map[string]*fileAgentTicket
	fileConnections     map[string]*fileConnection
	sshPending          map[string]*sshPending
	sshConnections      map[string]*sshConnection
	stateSubscribers    map[chan struct{}]struct{}
	migrationMu         sync.Mutex
	migrationTickets    map[string]migrationTicket
}

func (h *Hub) workspaceLock(terminal string) *sync.Mutex {
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(terminal))
	return &h.workspaceLocks[hash.Sum32()%uint32(len(h.workspaceLocks))]
}

func New(cfg Config) (*Hub, error) {
	if cfg.SessionTTL == 0 {
		cfg.SessionTTL = 30 * 24 * time.Hour
	}
	if cfg.SessionTTL < time.Hour || cfg.SessionTTL > 365*24*time.Hour {
		return nil, errors.New("session lifetime must be between one hour and one year")
	}
	cfg.PublicURL = strings.TrimRight(cfg.PublicURL, "/")
	if cfg.LegacyOrigin != "" {
		u, err := url.Parse(cfg.LegacyOrigin)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || cfg.LegacyOrigin == cfg.PublicURL {
			return nil, errors.New("legacy origin must be a different HTTPS origin")
		}
	}
	if !strings.HasPrefix(cfg.PublicURL, "https://") && !strings.HasPrefix(cfg.PublicURL, "http://127.0.0.1:") && !strings.HasPrefix(cfg.PublicURL, "http://localhost:") {
		return nil, errors.New("public URL must use HTTPS (HTTP allowed only for localhost development)")
	}
	s, err := OpenStore(cfg.DataDir, cfg.AdminUser, cfg.PasswordFile)
	if err != nil {
		return nil, err
	}
	dummy, _ := hashPassword(randomID())
	return &Hub{cfg: cfg, store: s, agents: map[string]*agentConn{}, requests: map[string]waiter{}, pending: map[string]*pending{}, attachments: map[string]*attachment{}, controllers: map[string]string{}, attempts: map[string]attempt{}, nonces: map[string]time.Time{}, dummyHash: dummy, migrationTickets: map[string]migrationTicket{}}, nil
}
func (h *Hub) Handler() http.Handler {
	m := http.NewServeMux()
	h.accountRoutes(m)
	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := h.store.db.Ping(); err != nil {
			failure(w, 503, "database unavailable")
			return
		}
		respond(w, 200, map[string]string{"status": "ok"})
	})
	m.HandleFunc("POST /api/login", h.signIn)
	if h.cfg.LegacyOrigin != "" {
		m.HandleFunc("GET /api/migration/config", h.migrationConfig)
		m.HandleFunc("POST /api/migration/issue", h.migrationIssue)
		m.HandleFunc("POST /api/migration/redeem", h.migrationRedeem)
		m.HandleFunc("GET /migration/frame", h.migrationFrame)
		m.HandleFunc("GET /migration/bridge.js", h.migrationScript)
	}
	m.HandleFunc("POST /api/logout", h.protected(h.signOut))
	m.HandleFunc("GET /api/me", h.protected(func(w http.ResponseWriter, r *http.Request, l login) {
		respond(w, 200, map[string]string{"username": l.Username, "csrf": l.CSRF})
	}))
	m.HandleFunc("POST /api/account/password", h.protected(h.changePassword))
	m.HandleFunc("GET /api/integrations/feishu", h.protected(h.feishuSettings))
	m.HandleFunc("PUT /api/integrations/feishu", h.protected(h.feishuSettings))
	m.HandleFunc("POST /api/integrations/feishu/test", h.protected(h.feishuTest))
	m.HandleFunc("GET /api/state", h.protected(h.state))
	m.HandleFunc("GET /api/events", h.protected(h.stateEvents))
	m.HandleFunc("POST /api/ssh/clients", h.protected(h.createSSHClient))
	m.HandleFunc("GET /api/ssh/clients", h.protected(h.listSSHClients))
	m.HandleFunc("DELETE /api/ssh/clients/{id}", h.protected(h.deleteSSHClient))
	m.HandleFunc("GET /api/ssh/nodes", h.sshNodes)
	m.HandleFunc("GET /api/ssh/terminals", h.sshTerminals)
	m.HandleFunc("DELETE /api/ssh/terminals/{id}", h.sshDeleteTerminal)
	m.HandleFunc("DELETE /api/ssh/client", h.revokeOwnSSHClient)
	m.HandleFunc("GET /api/ssh/nodes/{id}/connect", h.sshClientSocket)
	m.HandleFunc("GET /api/agent/ssh", h.sshAgentSocket)
	m.HandleFunc("POST /api/enrollments", h.protected(h.newEnrollment))
	m.HandleFunc("POST /api/terminals", h.protected(h.createTerminal))
	m.HandleFunc("PATCH /api/terminals/{id}", h.protected(h.renameTerminal))
	m.HandleFunc("PUT /api/terminals/{id}/task", h.protected(h.updateTask))
	m.HandleFunc("DELETE /api/terminals/{id}", h.protected(h.closeTerminal))
	m.HandleFunc("GET /api/terminals/{id}/workspace", h.protected(h.getWorkspace))
	m.HandleFunc("POST /api/terminals/{id}/workspace", h.protected(h.createWorkspace))
	m.HandleFunc("PUT /api/terminals/{id}/workspace", h.protected(h.changeWorkspace))
	m.HandleFunc("POST /api/workspaces/{id}/connections", h.protected(h.newFileConnection))
	m.HandleFunc("GET /api/workspaces/{id}/ws", h.protected(h.browserFileSocket))
	m.HandleFunc("POST /api/workspaces/{id}/downloads", h.protected(h.newDownloadTicket))
	m.HandleFunc("GET /api/workspaces/{id}/downloads/{ticket}", h.protected(h.downloadFile))
	m.HandleFunc("POST /api/terminal-startup", h.protected(h.recordTerminalStartup))
	m.HandleFunc("GET /api/terminals/{id}/ws", h.protected(h.browserSocket))
	m.HandleFunc("GET /api/terminals/{id}/stream", h.protected(h.terminalStream))
	m.HandleFunc("POST /api/terminal-streams/{stream}/input", h.protected(h.terminalStreamInput))
	m.HandleFunc("DELETE /api/nodes/{id}", h.protected(h.revokeNode))
	m.HandleFunc("GET /api/nodes/{id}/codex-history", h.protected(h.nodeCodexHistory))
	m.HandleFunc("POST /api/terminals/{id}/conversation", h.protected(h.terminalConversation))
	m.HandleFunc("GET /api/nodes/{id}/codex-settings", h.protected(h.nodeCodexSettings))
	m.HandleFunc("PUT /api/nodes/{id}/codex-settings", h.protected(h.nodeCodexSettings))
	m.HandleFunc("PATCH /api/nodes/{id}", h.protected(h.renameNode))
	m.HandleFunc("POST /api/nodes/{id}/codex-hooks", h.protected(h.installNodeCodexHooks))
	m.HandleFunc("POST /api/nodes/{id}/codex-cli", h.protected(h.installNodeCodexCLI))
	m.HandleFunc("GET /api/nodes/{id}/codex-cli", h.protected(h.nodeCodexCLIStatus))
	m.HandleFunc("DELETE /api/nodes/{id}/codex-hooks", h.protected(h.installNodeCodexHooks))
	m.HandleFunc("GET /api/nodes/{id}/directories", h.protected(h.directories))
	m.HandleFunc("POST /api/agent/enroll", h.enroll)
	m.HandleFunc("GET /api/agent/control", h.controlSocket)
	m.HandleFunc("GET /api/agent/data", h.dataSocket)
	m.HandleFunc("GET /api/agent/standby", h.standbySocket)
	m.HandleFunc("GET /api/agent/files", h.agentFileSocket)
	m.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) { failure(w, 404, "接口不存在") })
	m.HandleFunc("GET /html-preview-frame.html", func(w http.ResponseWriter, r *http.Request) {
		// Only this empty, opaque-origin frame can execute workspace HTML.
		w.Header().Set("Content-Security-Policy", "sandbox allow-scripts; default-src 'none'; script-src 'unsafe-inline' data:; style-src 'unsafe-inline' data:; img-src data:; font-src data:; media-src data:; connect-src 'none'; frame-src 'none'; object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'self'")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("Referrer-Policy", "no-referrer")
		http.ServeFile(w, r, filepath.Join(h.cfg.AssetsDir, "html-preview-frame.html"))
	})
	m.HandleFunc("/", h.assets)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/terminals/") && (strings.HasSuffix(r.URL.Path, "/ws") || strings.HasSuffix(r.URL.Path, "/stream")) && validStartupTrace(r.URL.Query().Get("trace")) {
			log.Printf("terminal startup trace=%s stage=http_ingress", r.URL.Query().Get("trace"))
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("X-Frame-Options", "DENY")
		frameSrc := "'self'"
		if h.cfg.LegacyOrigin != "" {
			frameSrc += " " + h.cfg.LegacyOrigin
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; connect-src 'self'; img-src 'self' data: blob:; font-src 'self'; frame-src "+frameSrc+"; object-src 'none'; base-uri 'none'; frame-ancestors 'none'")
		w.Header().Set("Cache-Control", "no-store")
		defer func() {
			if v := recover(); v != nil {
				log.Printf("http panic: %v", v)
				failure(w, 500, "内部错误")
			}
		}()
		m.ServeHTTP(w, r)
	})
}
func (h *Hub) Run(ctx context.Context) error {
	go h.runFeishuOutbox(ctx)
	go h.runCodexAccounts(ctx)
	go h.runCodexQuota(ctx)
	server := &http.Server{Addr: h.cfg.Addr, Handler: h.Handler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 75 * time.Second, MaxHeaderBytes: 32768}
	go func() {
		<-ctx.Done()
		h.mu.Lock()
		for _, a := range h.agents {
			a.socket.Close()
		}
		for _, a := range h.attachments {
			a.cancel()
		}
		for _, a := range h.fileConnections {
			a.cancel()
		}
		h.mu.Unlock()
		c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = server.Shutdown(c)
	}()
	log.Printf("Hub listening on %s; public URL %s", h.cfg.Addr, h.cfg.PublicURL)
	err := server.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
func (h *Hub) assets(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" && r.Method != "HEAD" {
		failure(w, 405, "不支持此操作")
		return
	}
	path := filepath.Clean("/" + r.URL.Path)
	if strings.HasPrefix(path, "/assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	}
	f := filepath.Join(h.cfg.AssetsDir, path)
	info, err := os.Stat(f)
	if errors.Is(err, fs.ErrNotExist) || err == nil && info.IsDir() {
		f = filepath.Join(h.cfg.AssetsDir, "index.html")
	}
	http.ServeFile(w, r, f)
}
func (h *Hub) state(w http.ResponseWriter, r *http.Request, l login) {
	nodes := []Node{}
	rows, err := h.store.db.Query("SELECT id,name,last_seen,hostname,platform,home,shell,version,capabilities,run_user,hardware,EXISTS(SELECT 1 FROM node_codex_settings WHERE node_id=nodes.id) FROM nodes WHERE revoked=0 ORDER BY name")
	if err != nil {
		failure(w, 500, "读取节点失败")
		return
	}
	for rows.Next() {
		var n Node
		var capabilities, hardware string
		if err = rows.Scan(&n.ID, &n.Name, &n.LastSeen, &n.Hostname, &n.Platform, &n.Home, &n.Shell, &n.Version, &capabilities, &n.RunUser, &hardware, &n.HasCodexProxy); err != nil {
			rows.Close()
			failure(w, 500, "读取节点失败")
			return
		}
		n.Capabilities = []string{}
		_ = json.Unmarshal([]byte(capabilities), &n.Capabilities)
		if hardware != "" {
			var h protocol.NodeHardware
			if json.Unmarshal([]byte(hardware), &h) == nil {
				n.Hardware = cleanHardware(&h)
			}
		}
		h.mu.Lock()
		n.Online = h.agents[n.ID] != nil
		h.mu.Unlock()
		nodes = append(nodes, n)
	}
	rows.Close()
	terms := []Terminal{}
	rows, err = h.store.db.Query("SELECT " + terminalFields + " FROM terminals ORDER BY created_at DESC")
	if err != nil {
		failure(w, 500, "读取终端失败")
		return
	}
	for rows.Next() {
		t, e := scanTerm(rows)
		if e != nil {
			rows.Close()
			failure(w, 500, "读取终端失败")
			return
		}
		h.mu.Lock()
		for _, a := range h.attachments {
			if a.terminalID == t.ID {
				t.Viewers++
			}
		}
		h.mu.Unlock()
		terms = append(terms, t)
	}
	rows.Close()
	rows, err = h.store.db.Query("SELECT terminal_id,note,tags,important,manual_status,codex_turn,codex_completed_at,codex_command,codex_status,codex_event,codex_observed_at,codex_detected,codex_details FROM terminal_tasks")
	if err != nil {
		failure(w, 500, "读取任务失败")
		return
	}
	tasks := map[string]*TaskInfo{}
	for rows.Next() {
		var id string
		var task TaskInfo
		var codexDetails string
		if err = rows.Scan(&id, &task.Note, &task.Tags, &task.Important, &task.ManualStatus, &task.CodexTurn, &task.CodexCompletedAt, &task.CodexCommand, &task.CodexStatus, &task.CodexEvent, &task.CodexObservedAt, &task.CodexDetected, &codexDetails); err != nil {
			rows.Close()
			failure(w, 500, "读取任务失败")
			return
		}
		_ = json.Unmarshal([]byte(codexDetails), &task.Codex)
		tasks[id] = &task
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		failure(w, 500, "读取任务失败")
		return
	}
	for i := range terms {
		terms[i].Task = tasks[terms[i].ID]
	}
	rows, err = h.store.db.Query("SELECT t.id,t.kind,COALESCE(w.id,''),COALESCE(NULLIF(a.label,''),a.email,'') FROM terminals t LEFT JOIN codex_accounts a ON a.id=t.codex_account LEFT JOIN workspaces w ON w.terminal_id=t.id")
	if err != nil {
		failure(w, 500, "读取终端类型失败")
		return
	}
	accounts := map[string]string{}
	kinds := map[string]string{}
	workspaces := map[string]string{}
	for rows.Next() {
		var id, kind, workspace, account string
		if err = rows.Scan(&id, &kind, &workspace, &account); err != nil {
			rows.Close()
			failure(w, 500, "读取终端类型失败")
			return
		}
		accounts[id] = account
		kinds[id] = kind
		workspaces[id] = workspace
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		failure(w, 500, "读取终端类型失败")
		return
	}
	for i := range terms {
		terms[i].CodexAccount = accounts[terms[i].ID]
		terms[i].Kind = kinds[terms[i].ID]
		terms[i].WorkspaceID = workspaces[terms[i].ID]
	}
	respond(w, 200, map[string]any{"nodes": nodes, "terminals": terms, "terminal_purge": true})
}

func (h *Hub) stateEvents(w http.ResponseWriter, r *http.Request, l login) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		failure(w, 500, "不支持事件流")
		return
	}
	ch := make(chan struct{}, 1)
	h.mu.Lock()
	if h.stateSubscribers == nil {
		h.stateSubscribers = map[chan struct{}]struct{}{}
	}
	h.stateSubscribers[ch] = struct{}{}
	h.mu.Unlock()
	defer func() { h.mu.Lock(); delete(h.stateSubscribers, ch); h.mu.Unlock() }()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, ": connected\n\n")
	flusher.Flush()
	t := time.NewTicker(20 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ch:
			_, _ = io.WriteString(w, "event: state\ndata: changed\n\n")
			flusher.Flush()
		case <-t.C:
			if _, ok := h.loginFor(r); !ok {
				return
			}
			_, _ = io.WriteString(w, ": keepalive\n\n")
			flusher.Flush()
		}
	}
}

func (h *Hub) publishState() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.stateSubscribers {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (h *Hub) installNodeCodexHooks(w http.ResponseWriter, r *http.Request, l login) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	command := "codex.install"
	if r.Method == "DELETE" {
		command = "codex.remove"
	}
	result, err := h.command(ctx, r.PathValue("id"), protocol.Message{Type: command})
	if err != nil {
		failure(w, 503, "节点离线或不支持安装，请先升级节点")
		return
	}
	if result.Error != "" {
		failure(w, 400, result.Error)
		return
	}
	respond(w, 200, map[string]bool{"ok": true})
}

func (h *Hub) installNodeCodexCLI(w http.ResponseWriter, r *http.Request, l login) {
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Minute)
	defer cancel()
	result, err := h.command(ctx, r.PathValue("id"), protocol.Message{Type: "codex.cli.install"})
	if err != nil {
		failure(w, 503, "节点离线或安装超时，请检查节点连接")
		return
	}
	if result.Error != "" {
		failure(w, 400, result.Error)
		return
	}
	respond(w, 200, map[string]string{"version": result.Version})
}

func (h *Hub) nodeCodexCLIStatus(w http.ResponseWriter, r *http.Request, l login) {
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	result, err := h.command(ctx, r.PathValue("id"), protocol.Message{Type: "codex.cli.status"})
	if err != nil {
		failure(w, 503, "无法检查 Codex，请检查节点连接")
		return
	}
	if result.Error != "" {
		failure(w, 400, result.Error)
		return
	}
	if result.CodexCLIStatus == nil {
		failure(w, 503, "节点未返回 Codex 状态，请更新节点 Agent")
		return
	}
	respond(w, 200, result.CodexCLIStatus)
}

type codexDB interface {
	Exec(string, ...any) (sql.Result, error)
}

func saveCodexObservation(db codexDB, node, id string, c *protocol.CodexObservation) error {
	if c == nil || validateID(id) != nil || len(c.TurnID) > 128 || len(c.CompletedAt) > 64 || len(c.LaunchCommand) > 4096 || len(c.EventID) > 128 || len(c.ObservedAt) > 64 {
		return errors.New("invalid Codex observation")
	}
	switch c.Status {
	case "", "ready", "running", "attention", "turn_ended", "interrupted", "session_ended", "unknown", "goal_active", "goal_complete", "goal_paused", "goal_blocked", "goal_budget_limited", "goal_usage_limited":
	default:
		return errors.New("invalid Codex status")
	}
	if c.Status != "" {
		if c.EventID == "" {
			return errors.New("missing event ID")
		}
		if _, err := time.Parse(time.RFC3339Nano, c.ObservedAt); err != nil {
			return errors.New("invalid event time")
		}
	}
	if len(c.ThreadID) > 128 {
		return errors.New("invalid Codex thread")
	}
	if c.Goal != nil {
		switch c.Goal.Status {
		case "active", "complete", "paused", "blocked", "budgetLimited", "usageLimited":
		default:
			return errors.New("invalid goal status")
		}
	}
	details, _ := json.Marshal(struct {
		Managed       bool                `json:"managed"`
		ThreadID      string              `json:"thread_id,omitempty"`
		TurnStartedAt int64               `json:"turn_started_at,omitempty"`
		Goal          *protocol.CodexGoal `json:"goal,omitempty"`
	}{c.Managed, c.ThreadID, c.TurnStartedAt, c.Goal})
	result, err := db.Exec(`INSERT INTO terminal_tasks(terminal_id,codex_turn,codex_completed_at,codex_command,codex_status,codex_event,codex_observed_at,codex_detected,codex_details)
	 SELECT id,?,?,?,?,?,?,?,? FROM terminals WHERE id=? AND node_id=?
	 ON CONFLICT(terminal_id) DO UPDATE SET
	 codex_turn=CASE WHEN excluded.codex_turn<>'' AND ((excluded.codex_observed_at='' AND terminal_tasks.codex_observed_at='') OR (excluded.codex_observed_at<>'' AND excluded.codex_observed_at>=terminal_tasks.codex_observed_at)) THEN excluded.codex_turn ELSE terminal_tasks.codex_turn END,
	 codex_completed_at=CASE WHEN excluded.codex_turn<>'' AND ((excluded.codex_observed_at='' AND terminal_tasks.codex_observed_at='') OR (excluded.codex_observed_at<>'' AND excluded.codex_observed_at>=terminal_tasks.codex_observed_at)) THEN excluded.codex_completed_at ELSE terminal_tasks.codex_completed_at END,
	 codex_command=CASE WHEN excluded.codex_command<>'' THEN excluded.codex_command ELSE terminal_tasks.codex_command END,
	 codex_status=CASE WHEN excluded.codex_observed_at<>'' AND excluded.codex_observed_at>=terminal_tasks.codex_observed_at THEN excluded.codex_status ELSE terminal_tasks.codex_status END,
	 codex_event=CASE WHEN excluded.codex_observed_at<>'' AND excluded.codex_observed_at>=terminal_tasks.codex_observed_at THEN excluded.codex_event ELSE terminal_tasks.codex_event END,
	 codex_observed_at=CASE WHEN excluded.codex_observed_at<>'' AND excluded.codex_observed_at>=terminal_tasks.codex_observed_at THEN excluded.codex_observed_at ELSE terminal_tasks.codex_observed_at END,
	 codex_detected=COALESCE(excluded.codex_detected,terminal_tasks.codex_detected),
    codex_details=CASE WHEN excluded.codex_observed_at<>'' AND excluded.codex_observed_at>=terminal_tasks.codex_observed_at THEN excluded.codex_details ELSE terminal_tasks.codex_details END`, c.TurnID, c.CompletedAt, c.LaunchCommand, c.Status, c.EventID, c.ObservedAt, c.Detected, string(details), id, node)
	if err == nil && c.Managed {
		if matched, _ := result.RowsAffected(); matched > 0 {
			_, err = db.Exec("UPDATE terminals SET kind='codex' WHERE id=? AND node_id=?", id, node)
		}
	}
	return err
}

func (h *Hub) updateTask(w http.ResponseWriter, r *http.Request, l login) {
	var in struct {
		Note         string `json:"note"`
		Tags         string `json:"tags"`
		Important    bool   `json:"important"`
		ManualStatus string `json:"manual_status"`
	}
	if !decode(w, r, &in) {
		return
	}
	in.Note = strings.TrimSpace(in.Note)
	in.Tags = strings.TrimSpace(in.Tags)
	if len(in.Note) > 2000 || len(in.Tags) > 300 {
		failure(w, 400, "备注或标签过长")
		return
	}
	switch in.ManualStatus {
	case "", "doing", "waiting", "done":
	default:
		failure(w, 400, "任务状态无效")
		return
	}
	if _, err := h.store.terminal(r.PathValue("id")); errors.Is(err, sql.ErrNoRows) {
		failure(w, 404, "终端不存在")
		return
	} else if err != nil {
		failure(w, 500, "读取失败")
		return
	}
	_, err := h.store.db.Exec("INSERT INTO terminal_tasks(terminal_id,note,tags,important,manual_status) VALUES(?,?,?,?,?) ON CONFLICT(terminal_id) DO UPDATE SET note=excluded.note,tags=excluded.tags,important=excluded.important,manual_status=excluded.manual_status", r.PathValue("id"), in.Note, in.Tags, in.Important, in.ManualStatus)
	if err != nil {
		failure(w, 500, "保存任务失败")
		return
	}
	respond(w, 200, map[string]bool{"ok": true})
}
func (h *Hub) newEnrollment(w http.ResponseWriter, r *http.Request, l login) {
	token := randomID()
	expiry := time.Now().Add(10 * time.Minute)
	_, err := h.store.db.Exec("INSERT INTO enrollments VALUES(?,?)", digest(token), expiry.Unix())
	if err != nil {
		failure(w, 500, "创建令牌失败")
		return
	}
	_, _ = h.store.db.Exec("DELETE FROM enrollments WHERE expires<?", time.Now().Unix())
	_, _ = h.store.db.Exec("DELETE FROM enrollment_claims WHERE expires<?", time.Now().Unix())
	respond(w, 201, map[string]string{"token": token, "expires_at": expiry.UTC().Format(time.RFC3339), "hub": h.cfg.PublicURL})
}
func (h *Hub) nodeOnline(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.agents[id] != nil
}
func (h *Hub) createTerminal(w http.ResponseWriter, r *http.Request, l login) {
	var in struct {
		NodeID string                       `json:"node_id"`
		Name   string                       `json:"name"`
		Cwd    string                       `json:"cwd"`
		Launch *protocol.CodexLaunchOptions `json:"launch,omitempty"`
	}
	if !decode(w, r, &in) {
		return
	}
	if err := in.Launch.Validate(); err != nil {
		failure(w, 400, err.Error())
		return
	}
	if in.Launch != nil {
		var raw string
		if h.store.db.QueryRow("SELECT capabilities FROM nodes WHERE id=? AND revoked=0", in.NodeID).Scan(&raw) != nil {
			failure(w, 404, "节点不存在")
			return
		}
		var caps []string
		_ = json.Unmarshal([]byte(raw), &caps)
		supported := false
		for _, c := range caps {
			if c == "managed-codex-v1" {
				supported = true
			}
		}
		if in.Launch.AccountID != "" && !slices.Contains(caps, protocol.CodexAccountsCapability) {
			failure(w, 409, "请先升级节点以使用多账号")
			return
		}
		if !supported {
			failure(w, 409, "请先升级此节点软件以使用受管 Codex 会话")
			return
		}
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 100 || len(in.Cwd) > 4096 {
		failure(w, 400, "终端名称或目录无效")
		return
	}
	h.nodeMu.RLock()
	defer h.nodeMu.RUnlock()
	if !h.nodeOnline(in.NodeID) {
		failure(w, 409, "节点当前离线")
		return
	}
	var home string
	if h.store.db.QueryRow("SELECT home FROM nodes WHERE id=? AND revoked=0", in.NodeID).Scan(&home) != nil {
		failure(w, 404, "节点不存在")
		return
	}
	if in.Cwd == "" {
		in.Cwd = home
	}
	if !filepath.IsAbs(in.Cwd) || strings.ContainsRune(in.Cwd, 0) {
		failure(w, 400, "工作目录必须是绝对路径")
		return
	}
	id := randomID()
	lock := h.workspaceLock(id)
	lock.Lock()
	defer lock.Unlock()
	ts := now()
	kind := "terminal"
	if in.Launch != nil {
		kind = "codex"
	}
	accountID, accountName := "", ""
	if in.Launch != nil {
		accountID = in.Launch.AccountID
	}
	if accountID != "" {
		h.accountBindingsMu.Lock()
		if h.store.db.QueryRow("SELECT COALESCE(NULLIF(a.label,''),a.email) FROM codex_bindings b JOIN codex_accounts a ON a.id=b.account_id WHERE b.node_id=? AND b.account_id=?", in.NodeID, accountID).Scan(&accountName) != nil {
			h.accountBindingsMu.Unlock()
			failure(w, 409, "该账号尚未在所选节点授权")
			return
		}
	}
	_, err := h.store.db.Exec("INSERT INTO terminals("+terminalFields+",kind,codex_account) VALUES(?,?,?,?,?,?,?,?,?,NULL,?,?)", id, in.NodeID, in.Name, in.Cwd, "running", "creating", ts, ts, "", kind, accountID)
	if accountID != "" {
		h.accountBindingsMu.Unlock()
	}
	if err != nil {
		failure(w, 500, "保存终端失败")
		return
	}
	result, e := h.command(context.Background(), in.NodeID, protocol.Message{Type: "create", TerminalID: id, Session: &protocol.Session{ID: id, Name: in.Name, Cwd: in.Cwd, CreatedAt: ts, Launch: in.Launch}})
	if e == nil {
		h.applyResult(id, result)
	} else {
		_, _ = h.store.db.Exec("UPDATE terminals SET observed_state='error',error=?,updated_at=? WHERE id=? AND observed_state='creating'", "创建终端失败："+e.Error(), now(), id)
	}
	t, _ := h.store.terminal(id)
	t.Kind = kind
	t.CodexAccount = accountName
	respond(w, 201, t)
}
func (h *Hub) renameTerminal(w http.ResponseWriter, r *http.Request, l login) {
	var in struct {
		Name string `json:"name"`
	}
	if !decode(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 100 {
		failure(w, 400, "名称需要 1–100 字节")
		return
	}
	result, err := h.store.db.Exec("UPDATE terminals SET name=?,updated_at=? WHERE id=?", in.Name, now(), r.PathValue("id"))
	if err != nil {
		failure(w, 500, "保存失败")
		return
	}
	n, _ := result.RowsAffected()
	if n == 0 {
		failure(w, 404, "终端不存在")
		return
	}
	respond(w, 200, map[string]bool{"ok": true})
}
func (h *Hub) closeTerminal(w http.ResponseWriter, r *http.Request, l login) {
	id := r.PathValue("id")
	lock := h.workspaceLock(id)
	lock.Lock()
	defer lock.Unlock()
	t, err := h.store.terminal(id)
	if errors.Is(err, sql.ErrNoRows) {
		respond(w, 200, map[string]bool{"deleted": true})
		return
	}
	if err != nil {
		failure(w, 500, "读取终端失败")
		return
	}
	if _, err = h.store.db.Exec("DELETE FROM terminals WHERE id=?", id); err != nil {
		failure(w, 500, "删除终端失败")
		return
	}
	h.disconnectDeletedTerminal(id)
	h.publishState()
	if h.nodeOnline(t.NodeID) {
		if h.workspaceNodeCapability(t.NodeID, "terminal-purge-v1") {
			h.scheduleTerminalCleanup(t.NodeID)
		} else {
			go h.command(context.Background(), t.NodeID, protocol.Message{Type: "close", TerminalID: id})
		}
	}
	respond(w, 200, map[string]bool{"deleted": true})

}
func (h *Hub) renameNode(w http.ResponseWriter, r *http.Request, l login) {
	var in struct {
		Name string `json:"name"`
	}
	if !decode(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 100 {
		failure(w, 400, "节点名称需要 1–100 字节")
		return
	}
	result, err := h.store.db.Exec("UPDATE nodes SET name=? WHERE id=? AND revoked=0", in.Name, r.PathValue("id"))
	if err != nil {
		failure(w, 500, "保存节点名称失败")
		return
	}
	count, _ := result.RowsAffected()
	if count == 0 {
		failure(w, 404, "节点不存在")
		return
	}
	respond(w, 200, map[string]bool{"ok": true})
}
func (h *Hub) revokeNode(w http.ResponseWriter, r *http.Request, l login) {
	id := r.PathValue("id")
	h.nodeMu.Lock()
	defer h.nodeMu.Unlock()
	rows, err := h.store.db.Query("SELECT id,observed_state FROM terminals WHERE node_id=? UNION ALL SELECT id,'pending' FROM terminal_cleanup WHERE node_id=?", id, id)
	if err != nil {
		failure(w, 500, "读取节点终端失败")
		return
	}
	type nodeTerminal struct{ id, state string }
	terminals := []nodeTerminal{}
	openTerminalIDs := []string{}
	for rows.Next() {
		var terminal nodeTerminal
		if err = rows.Scan(&terminal.id, &terminal.state); err != nil {
			rows.Close()
			failure(w, 500, "读取节点终端失败")
			return
		}
		terminals = append(terminals, terminal)
		if terminal.state != "closed" {
			openTerminalIDs = append(openTerminalIDs, terminal.id)
		}
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		failure(w, 500, "读取节点终端失败")
		return
	}
	rows.Close()

	// Ask an online Agent to stop its processes before revoking its identity.
	// The database update below also closes every terminal record, including
	// records on an offline node which cannot receive this command.
	confirmed, err := h.closeNodeTerminalsForRevoke(id, openTerminalIDs)
	if err != nil {
		failure(w, 503, "节点尚未确认清理所有终端，请稍后重试撤销")
		return
	}

	if h.nodeOnline(id) {
		var profiles int
		err = h.store.db.QueryRow("SELECT (SELECT count(*) FROM codex_bindings WHERE node_id=?)+(SELECT count(*) FROM codex_device_logins WHERE node_id=? AND state='pending')", id, id).Scan(&profiles)
		if err != nil {
			failure(w, 500, "读取节点授权失败")
			return
		}
		if profiles > 0 {
			m, e := h.accountCall(r.Context(), id, protocol.Message{Type: "codex.account.clear"})
			if e != nil || m.Error != "" {
				failure(w, 503, "节点尚未确认清除 Codex 授权，请稍后重试")
				return
			}
		}
	}
	tx, err := h.store.db.Begin()
	if err != nil {
		failure(w, 500, "保存失败")
		return
	}
	defer tx.Rollback()
	// The deletion trigger queues terminal IDs while the identity is active.
	// A revoked node can subsequently only acknowledge its own queued purges.
	if _, err = tx.Exec("DELETE FROM terminals WHERE node_id=?", id); err != nil {
		failure(w, 500, "关闭节点终端失败")
		return
	}
	if _, err = tx.Exec("UPDATE nodes SET revoked=1 WHERE id=?", id); err != nil {
		failure(w, 500, "保存失败")
		return
	}
	if confirmed {
		for _, terminal := range openTerminalIDs {
			if _, err = tx.Exec("DELETE FROM terminal_cleanup WHERE id=? AND node_id=?", terminal, id); err != nil {
				failure(w, 500, "清理节点失败")
				return
			}
		}
	}
	for _, query := range []string{"DELETE FROM codex_device_logins WHERE node_id=?", "DELETE FROM codex_bindings WHERE node_id=?"} {
		if _, err = tx.Exec(query, id); err != nil {
			failure(w, 500, "清理节点账号绑定失败")
			return
		}
	}
	if _, err = tx.Exec("DELETE FROM codex_accounts WHERE NOT EXISTS(SELECT 1 FROM codex_bindings b WHERE b.account_id=codex_accounts.id)"); err != nil {
		failure(w, 500, "清理节点账号记录失败")
		return
	}
	if _, err = tx.Exec("DELETE FROM node_codex_settings WHERE node_id=?", id); err != nil {
		failure(w, 500, "清理节点配置失败")
		return
	}
	if err = tx.Commit(); err != nil {
		failure(w, 500, "保存失败")
		return
	}
	h.mu.Lock()
	h.cancelFileConnectionsLocked(func(c *fileConnection) bool { return c.nodeID == id })
	h.cancelSSHConnectionsLocked(func(c *sshConnection) bool { return c.nodeID == id })
	h.removeFileTicketsLocked(func(t *fileBrowserTicket) bool { return t.nodeID == id })
	if a := h.agents[id]; a != nil {
		a.socket.Close()
		delete(h.agents, id)
	}
	for _, a := range h.attachments {
		if a.nodeID == id {
			a.cancel()
		}
	}
	h.mu.Unlock()
	for _, terminal := range terminals {
		h.disconnectDeletedTerminal(terminal.id)
	}
	h.publishState()
	respond(w, 200, map[string]bool{"ok": true})
}

func (h *Hub) closeNodeTerminalsForRevoke(node string, terminalIDs []string) (bool, error) {
	if !h.nodeOnline(node) {
		return false, nil
	}
	purge := h.workspaceNodeCapability(node, "terminal-purge-v1")
	kind := "close"
	if purge {
		kind = "purge"
	}
	failed := make(chan struct{}, 1)
	ctx, cancel := context.WithTimeout(context.Background(), (time.Duration(len(terminalIDs))+1)*45*time.Second)
	defer cancel()
	semaphore := make(chan struct{}, 8)
	var workers sync.WaitGroup
	for _, terminalID := range terminalIDs {
		select {
		case semaphore <- struct{}{}:
		case <-ctx.Done():
			workers.Wait()
			return false, ctx.Err()
		}
		workers.Add(1)
		go func(id string) {
			defer workers.Done()
			defer func() { <-semaphore }()
			result, err := h.command(ctx, node, protocol.Message{Type: kind, TerminalID: id})
			if err != nil || result.Error != "" || result.Session == nil || result.Session.State != "closed" || result.Session.ID != id {
				select {
				case failed <- struct{}{}:
				default:
				}
				return
			}
			h.applyResult(id, result)
		}(terminalID)
	}
	workers.Wait()
	select {
	case <-failed:
		return false, errors.New("节点清理失败")
	default:
		return purge, nil
	}
}

func (h *Hub) ensureDefaultCodexHooks(node string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	result, err := h.command(ctx, node, protocol.Message{Type: "codex.install"})
	if err != nil {
		log.Printf("default Codex Hooks install for node %s: %v", node, err)
		return
	}
	if result.Error != "" {
		log.Printf("default Codex Hooks install for node %s: %s", node, result.Error)
	}
}

func (h *Hub) command(ctx context.Context, node string, msg protocol.Message) (protocol.Message, error) {
	msg.RequestID = randomID()
	ch := make(chan protocol.Message, 1)
	h.mu.Lock()
	a := h.agents[node]
	if a == nil {
		h.mu.Unlock()
		return protocol.Message{}, errors.New("node offline")
	}
	h.requests[msg.RequestID] = waiter{node, ch}
	h.mu.Unlock()
	defer func() { h.mu.Lock(); delete(h.requests, msg.RequestID); h.mu.Unlock() }()
	if err := a.socket.JSON(msg); err != nil {
		return protocol.Message{}, err
	}
	commandWait := 12 * time.Second
	if strings.HasPrefix(msg.Type, "codex.account.") {
		commandWait = 35 * time.Second
	}
	if msg.Type == "codex.cli.install" {
		commandWait = 4 * time.Minute
	}
	if msg.Type == "create" || msg.Type == "close" || msg.Type == "purge" {
		commandWait = 45 * time.Second
	}
	select {
	case result := <-ch:
		return result, nil
	case <-time.After(commandWait):
		return protocol.Message{}, errors.New("node response timeout")
	case <-ctx.Done():
		if msg.Type == "codex.history" || msg.Type == "codex.conversation" {
			go func() { _ = a.socket.JSON(protocol.Message{Type: "codex.history.cancel", RequestID: msg.RequestID}) }()
		}
		return protocol.Message{}, ctx.Err()
	}
}
func (h *Hub) applyResult(id string, msg protocol.Message) {
	if msg.Session != nil {
		_, _ = h.store.db.Exec("UPDATE terminals SET observed_state=?,error=?,exit_code=?,updated_at=? WHERE id=?", msg.Session.State, msg.Session.Error, msg.Session.ExitCode, now(), id)
	} else if msg.Error != "" {
		_, _ = h.store.db.Exec("UPDATE terminals SET observed_state='error',error=?,updated_at=? WHERE id=?", msg.Error, now(), id)
	}
}
func (h *Hub) applyInventory(node string, msg protocol.Message) {
	tx, err := h.store.db.Begin()
	if err != nil {
		log.Printf("inventory database: %v", err)
		return
	}
	defer tx.Rollback()
	var previousBoot string
	if err = tx.QueryRow("SELECT boot_id FROM nodes WHERE id=? AND revoked=0", node).Scan(&previousBoot); err != nil {
		return
	}
	capabilities, _ := json.Marshal(msg.Capabilities)
	if msg.Capabilities == nil {
		capabilities = []byte("[]")
	}
	_, err = tx.Exec("UPDATE nodes SET last_seen=?,hostname=?,platform=?,home=?,shell=?,version=?,boot_id=?,capabilities=?,run_user=CASE WHEN ?<>'' THEN ? ELSE run_user END WHERE id=?", now(), msg.Hostname, msg.Platform, msg.Home, msg.Shell, msg.Version, msg.BootID, string(capabilities), msg.RunUser, msg.RunUser, node)
	if err != nil {
		log.Printf("inventory update: %v", err)
		return
	}
	if hardware := encodeHardware(msg.Hardware); hardware != "" {
		if _, err = tx.Exec("UPDATE nodes SET hardware=? WHERE id=?", hardware, node); err != nil {
			log.Printf("inventory hardware update: %v", err)
			return
		}
	}
	legacyStops := []protocol.Message{}
	seen := map[string]bool{}
	complete := msg.Complete
	detach := []string{}
	var erased []string
	supportsPurge := slices.Contains(msg.Capabilities, "terminal-purge-v1")
	for _, session := range msg.Sessions {
		if validateID(session.ID) != nil {
			complete = false
			continue
		}
		switch session.State {
		case "creating", "running", "exited", "closed", "lost", "error":
		default:
			complete = false
			continue
		}
		seen[session.ID] = true
		if session.State == "closed" {
			// An older Hub backup can lack an already closed node-side record.
			// Only the authenticated owner's explicit closed state authorizes erasure.
			result, e := tx.Exec("DELETE FROM terminals WHERE node_id=? AND id=?", node, session.ID)
			if e != nil {
				return
			}
			if n, _ := result.RowsAffected(); n > 0 {
				erased = append(erased, session.ID)
			} else if supportsPurge {
				if _, e = tx.Exec(`INSERT OR IGNORE INTO terminal_cleanup(id,node_id)
     SELECT ?,id FROM nodes WHERE id=? AND revoked=0 AND NOT EXISTS(SELECT 1 FROM terminals WHERE id=?)`, session.ID, node, session.ID); e != nil {
					return
				}
			}
			continue
		}
		result, err := tx.Exec("UPDATE terminals SET observed_state=?,error=?,exit_code=?,updated_at=? WHERE id=? AND node_id=?", session.State, session.Error, session.ExitCode, now(), session.ID, node)
		if err != nil {
			log.Printf("inventory session update: %v", err)
			return
		}
		matched, _ := result.RowsAffected()
		if matched == 0 && !supportsPurge {
			var known bool
			if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM terminal_cleanup WHERE id=? AND node_id=?)", session.ID, node).Scan(&known); err != nil {
				return
			}
			if known {
				legacyStops = append(legacyStops, protocol.Message{Type: "close", TerminalID: session.ID})
			}
		}
		if matched > 0 && session.Codex != nil {
			err = saveCodexObservation(tx, node, session.ID, safeCodexObservation(session.Codex))
			if err != nil {
				log.Printf("task inventory update: %v", err)
				return
			}
		}
		if session.State == "lost" || session.State == "error" {
			detach = append(detach, session.ID)
		}
	}
	rows, err := tx.Query("SELECT "+terminalFields+" FROM terminals WHERE node_id=?", node)
	if err != nil {
		return
	}
	list := []Terminal{}
	for rows.Next() {
		t, e := scanTerm(rows)
		if e != nil {
			rows.Close()
			return
		}
		list = append(list, t)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return
	}
	commands := legacyStops
	for _, t := range list {
		if complete && !seen[t.ID] && (t.State == "running" || t.State == "exited") {
			reason := "节点已同步完整清单，但未发现此会话；记录已保留，可重新创建"
			if previousBoot != "" && msg.BootID != "" && previousBoot != msg.BootID {
				reason = "节点已重启，原终端进程已结束；记录已保留，可重新创建"
			}
			if _, err = tx.Exec("UPDATE terminals SET observed_state='lost',error=?,updated_at=? WHERE id=?", reason, now(), t.ID); err != nil {
				return
			}
			detach = append(detach, t.ID)
		}
		command := protocol.Message{TerminalID: t.ID}
		if t.Desired == "closed" && t.State != "closed" {
			command.Type = "close"
		} else if t.State == "creating" && !seen[t.ID] && complete {
			created, _ := time.Parse(time.RFC3339, t.CreatedAt)
			if time.Since(created) < 2*time.Minute {
				continue
			}
			var kind string
			if err = tx.QueryRow("SELECT kind FROM terminals WHERE id=?", t.ID).Scan(&kind); err != nil {
				return
			}
			if kind == "codex" {
				if _, err = tx.Exec("UPDATE terminals SET observed_state='error',error=? WHERE id=?", "节点未确认 Codex 启动，请重新创建", t.ID); err != nil {
					return
				}
				continue
			}
			command.Type = "create"
			command.Session = &protocol.Session{ID: t.ID, Name: t.Name, Cwd: t.Cwd, CreatedAt: t.CreatedAt}
		} else {
			continue
		}
		commands = append(commands, command)
	}
	if err = tx.Commit(); err != nil {
		log.Printf("inventory commit: %v", err)
		return
	}
	for _, id := range erased {
		h.disconnectDeletedTerminal(id)
	}
	if len(erased) > 0 {
		h.publishState()
	}
	if supportsPurge {
		h.scheduleTerminalCleanup(node)
	}
	for _, capability := range msg.Capabilities {
		if capability == "workspace-control-v1" {
			h.scheduleWorkspaceRecovery(node)
			break
		}
	}
	for _, id := range detach {
		h.closeTerminalAttachments(id)
	}
	for _, command := range commands {
		go func() {
			if command.Type == "create" {
				lock := h.workspaceLock(command.TerminalID)
				lock.Lock()
				defer lock.Unlock()
				terminal, err := h.store.terminal(command.TerminalID)
				if err != nil || terminal.NodeID != node || terminal.State != "creating" {
					return
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if result, e := h.command(ctx, node, command); e == nil {
				h.applyResult(command.TerminalID, result)
			}
		}()
	}
}
func (h *Hub) controlSocket(w http.ResponseWriter, r *http.Request) {
	node, ok := h.signedAgentIdentity(r, true)
	if !ok {
		failure(w, 401, "节点认证失败")
		return
	}
	conn, err := (&websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return r.Header.Get("Origin") == "" }}).Upgrade(w, r, nil)
	if err != nil {
		return
	}
	s := &protocol.Socket{Conn: conn}
	s.SetReadLiveness(2 << 20)
	defer s.Close()
	done := make(chan struct{})
	defer close(done)
	go s.Heartbeat(done)
	a := &agentConn{socket: s, nodeID: node, done: done}
	// Recheck revocation after the upgrade under the same lock used by node
	// removal. A handshake authenticated just before revocation cannot
	// reinstall the node's control connection afterwards.
	h.nodeMu.Lock()
	var revoked int
	if h.store.db.QueryRow("SELECT revoked FROM nodes WHERE id=?", node).Scan(&revoked) != nil {
		h.nodeMu.Unlock()
		return
	}
	if revoked != 0 {
		// Never publish revoked connections in agents or accept their inventories.
		h.nodeMu.Unlock()
		h.finishRevokedCleanup(node, s)
		return
	}
	if err := s.JSON(protocol.Message{Type: "hub.transport", WarmConnections: 2}); err != nil {
		h.nodeMu.Unlock()
		return
	}
	h.mu.Lock()
	old := h.agents[node]
	h.agents[node] = a
	if old != nil {
		h.cancelFileConnectionsLocked(func(c *fileConnection) bool { return c.agent == old })
		h.cancelSSHConnectionsLocked(func(c *sshConnection) bool { return c.agent == old })
		old.socket.Close()
	}
	h.mu.Unlock()
	h.nodeMu.Unlock()
	log.Printf("node connected: %s", node)
	defer func() {
		h.mu.Lock()
		if h.agents[node] == a {
			delete(h.agents, node)
			h.cancelFileConnectionsLocked(func(c *fileConnection) bool { return c.agent == a })
			h.cancelSSHConnectionsLocked(func(c *sshConnection) bool { return c.agent == a })
			for _, at := range h.attachments {
				if at.nodeID == node {
					at.cancel()
				}
			}
		}
		h.mu.Unlock()
		log.Printf("node disconnected: %s", node)
	}()
	codexHooksScheduled := false
	for {
		var msg protocol.Message
		if err = conn.ReadJSON(&msg); err != nil {
			return
		}
		switch msg.Type {
		case "inventory":
			h.applyInventory(node, msg)
			if !codexHooksScheduled {
				for _, capability := range msg.Capabilities {
					if capability == "codex-hooks-v1" {
						codexHooksScheduled = true
						go h.ensureDefaultCodexHooks(node)
						break
					}
				}
			}
		case "codex.update":
			if err := saveCodexObservation(h.store.db, node, msg.TerminalID, safeCodexObservation(msg.Codex)); err == nil {
				h.publishState()
			}
		case "codex.notice":
			if err := h.receiveCodexNotice(node, msg); err != nil {
				if errors.Is(err, errGoalMetadataPending) {
					continue
				}
				log.Printf("codex notice: %v", err)
				return
			}
			if err := s.JSON(protocol.Message{Type: "codex.notice.ack", RequestID: msg.RequestID}); err != nil {
				return
			}
		case "result":
			h.mu.Lock()
			wait, exists := h.requests[msg.RequestID]
			h.mu.Unlock()
			if exists && wait.nodeID == node {
				select {
				case wait.ch <- msg:
				default:
				}
			}
		}
	}
}
func (h *Hub) closeLogin(hash string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cancelFileConnectionsLocked(func(c *fileConnection) bool { return c.loginHash == hash })
	h.removeFileTicketsLocked(func(t *fileBrowserTicket) bool { return t.loginHash == hash })
	for _, a := range h.attachments {
		if a.loginHash == hash {
			a.cancel()
		}
	}
}
func (h *Hub) closeOtherLogins(hash string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cancelSSHConnectionsLocked(func(c *sshConnection) bool { return true })
	h.cancelFileConnectionsLocked(func(c *fileConnection) bool { return c.loginHash != hash })
	h.removeFileTicketsLocked(func(t *fileBrowserTicket) bool { return t.loginHash != hash })
	for _, a := range h.attachments {
		if a.loginHash != hash {
			a.cancel()
		}
	}
}
func (h *Hub) closeTerminalAttachments(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, a := range h.attachments {
		if a.terminalID == id {
			a.cancel()
		}
	}
}
func (h *Hub) dataSocket(w http.ResponseWriter, r *http.Request) {
	node, ok := h.agentIdentity(r)
	if !ok {
		failure(w, 401, "节点认证失败")
		return
	}
	ticket := r.Header.Get("X-Workdeck-Ticket")
	h.mu.Lock()
	p := h.pending[ticket]
	if p == nil || p.nodeID != node || time.Now().After(p.expires) {
		h.mu.Unlock()
		failure(w, 403, "连接凭证失效")
		return
	}
	delete(h.pending, ticket)
	h.mu.Unlock()
	conn, err := (&websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return r.Header.Get("Origin") == "" }}).Upgrade(w, r, nil)
	if err != nil {
		return
	}
	s := &protocol.Socket{Conn: conn}
	s.SetReadLiveness(1 << 20)
	select {
	case p.ch <- s:
	case <-time.After(time.Second):
		s.Close()
	}
}
func clampSize(n uint16, min, max uint16) uint16 {
	if n < min {
		return min
	}
	if n > max {
		return max
	}
	return n
}

// Capture only when Windows attachments to this node belong to one login.
// Multiple terminal tabs from that login are fine; ambiguous devices are not.
func (h *Hub) allowWindowsRTCTrace(a *attachment) bool {
	if !a.windows {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, other := range h.attachments {
		if other.nodeID == a.nodeID && other.windows && other.loginHash != a.loginHash {
			return false
		}
	}
	return true
}
func (h *Hub) browserSocket(w http.ResponseWriter, r *http.Request, l login) {
	h.serveTerminalBrowser(w, r, l, false)
}
func (h *Hub) serveTerminalBrowser(w http.ResponseWriter, r *http.Request, l login, streaming bool) {
	started := time.Now()
	trace := r.URL.Query().Get("trace")
	if !validStartupTrace(trace) {
		trace = "legacy"
	}
	stage := func(name string) {
		log.Printf("terminal startup trace=%s stage=%s elapsed_ms=%d", trace, name, time.Since(started).Milliseconds())
	}
	stage("hub_received")
	t, err := h.store.terminal(r.PathValue("id"))
	if err != nil {
		failure(w, 404, "终端不存在")
		return
	}
	if t.Desired == "closed" || t.State == "closed" || t.State == "lost" || t.State == "error" {
		failure(w, 409, "终端已结束或不可用")
		return
	}
	h.mu.Lock()
	agent := h.agents[t.NodeID]
	h.mu.Unlock()
	if agent == nil {
		failure(w, 409, "节点离线")
		return
	}
	var browser browserPeer
	if streaming {
		peer, cleanup, e := h.newStreamBrowser(w, r, l)
		if e != nil {
			return
		}
		defer cleanup()
		browser = peer
	} else {
		conn, e := (&websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return r.Header.Get("Origin") == h.cfg.PublicURL }}).Upgrade(w, r, nil)
		if e != nil {
			return
		}
		socket := &protocol.Socket{Conn: conn}
		socket.SetReadLiveness(65536)
		browser = socket
	}

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer browser.Close()
	go func() { <-ctx.Done(); browser.Close() }()
	if r.URL.Query().Get("deferred") == "1" {
		timer := time.AfterFunc(8*time.Second, browser.Close)
		var start protocol.Frame
		kind, payload, e := browser.ReadMessage()
		timer.Stop()
		if e != nil || kind != websocket.TextMessage || json.Unmarshal(payload, &start) != nil || start.Type != "start" {
			stage("unselected_browser_closed")
			return
		}
		stage("browser_selected")
	}
	if r.URL.Query().Get("probe_only") == "1" {
		h.serveTerminalProbe(ctx, browser, l, t.ID)
		return
	}
	a := &attachment{done: ctx.Done(), id: randomID(), terminalID: t.ID, nodeID: t.NodeID, loginHash: l.Hash, browser: browser, cancel: cancel, windows: strings.Contains(r.UserAgent(), "Windows")}
	ticket := randomID()
	p := &pending{nodeID: t.NodeID, terminalID: t.ID, ch: make(chan *protocol.Socket), expires: time.Now().Add(15 * time.Second)}
	// A deferred browser may have upgraded before the user deleted its
	// terminal. Serialize the final existence check and lease registration.
	lock := h.workspaceLock(t.ID)
	lock.Lock()
	if _, err := h.store.terminal(t.ID); err != nil {
		lock.Unlock()
		return
	}
	h.mu.Lock()
	controller := h.controllers[t.ID]
	if controller == "" || r.URL.Query().Get("takeover") == "1" {
		h.controllers[t.ID] = a.id
		if old := h.attachments[controller]; old != nil {
			old.cancel()
		}
	} else {
		a.readonly = true
	}
	h.attachments[a.id] = a
	h.pending[ticket] = p
	h.mu.Unlock()
	lock.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.attachments, a.id)
		delete(h.pending, ticket)
		if h.controllers[t.ID] == a.id {
			delete(h.controllers, t.ID)
		}
		h.mu.Unlock()
	}()
	// Closing a view never closes its tmux session.
	go func() { <-ctx.Done(); browser.Close() }()
	attachMessage := protocol.Message{Type: "attach", TerminalID: t.ID, Ticket: ticket, ReadOnly: a.readonly, Cols: 100, Rows: 30}
	var data *protocol.Socket
	if lease := h.claimWarm(agent); lease != nil {
		stage("warm_connection_claimed")
		claim := attachMessage
		claim.Prepared = true
		if agent.socket.JSON(claim) == nil && lease.socket.JSON(attachMessage) == nil {
			select {
			case <-lease.ready:
				data = lease.socket
			case <-lease.dead:
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
		}
		if data != nil {
			defer lease.releaseOnce()
		} else {
			lease.releaseOnce()
			lease.socket.Close()
		}
	}
	if data == nil {
		stage("dispatch_agent")
		if err = agent.socket.JSON(attachMessage); err != nil {
			return
		}
		select {
		case data = <-p.ch:
			stage("agent_data_connected")
		case <-ctx.Done():
			return
		case <-time.After(15 * time.Second):
			stage("agent_timeout")
			_ = browser.JSON(protocol.Frame{Type: "error", Message: "连接节点超时，请重试"})
			return
		}
	}

	h.mu.Lock()
	a.agent = data
	h.mu.Unlock()
	defer data.Close()
	go func() { <-ctx.Done(); data.Close() }()
	done := make(chan struct{})
	defer close(done)
	go browser.Heartbeat(done)
	go data.Heartbeat(done)
	if err = browser.JSON(protocol.Frame{Type: "ready", ReadOnly: a.readonly}); err != nil {
		return
	}
	errorsCh := make(chan error, 2)
	var firstOutput atomic.Bool
	var nodeTraceAvailable atomic.Bool
	go func() {
		for {
			kind, b, e := data.Conn.ReadMessage()
			if e != nil {
				errorsCh <- e
				return
			}
			if kind != websocket.BinaryMessage && kind != websocket.TextMessage {
				continue
			}
			if kind == websocket.TextMessage {
				var f protocol.Frame
				if json.Unmarshal(b, &f) == nil && f.Type == "probe-reply" {
					h.mu.Lock()
					waiter := a.testProbes[f.ID]
					h.mu.Unlock()
					if waiter != nil {
						select {
						case waiter <- f:
						default:
						}
						continue
					}
				}
				if json.Unmarshal(b, &f) == nil && f.Type == "rtc-config" {
					nodeTraceAvailable.Store(f.RTCTraceAvailable)
				}
			}
			if kind == websocket.BinaryMessage && firstOutput.CompareAndSwap(false, true) {
				stage("first_output_received")
			}
			if e = browser.Write(kind, b); e != nil {
				errorsCh <- e
				return
			}
		}
	}()
	go func() {
		for {
			kind, b, e := browser.ReadMessage()
			if e != nil {
				errorsCh <- e
				return
			}
			if kind == websocket.BinaryMessage {
				h.mu.Lock()
				controlling := h.controllers[t.ID] == a.id
				h.mu.Unlock()
				if a.readonly || !controlling {
					continue
				}
				if len(b) > 32768 {
					errorsCh <- fmt.Errorf("input too large")
					return
				}
				e = data.Write(kind, b)
			} else if kind == websocket.TextMessage {
				var f protocol.Frame
				if json.Unmarshal(b, &f) != nil {
					continue
				}
				switch f.Type {
				case "scroll-exit", "codex-find", "codex-latest", "codex-jump", "codex-jump-cancel":
					if f.Type == "codex-jump" && (!protocol.ValidThreadID(f.ID) || !f.Jump.Valid()) || f.Type == "codex-jump-cancel" && !protocol.ValidThreadID(f.ID) {
						continue
					}
					h.mu.Lock()
					controlling := h.controllers[t.ID] == a.id
					h.mu.Unlock()
					if !a.readonly && controlling {
						e = data.JSON(f)
					} else if f.Type == "codex-jump" {
						e = browser.JSON(protocol.Frame{Type: "codex-jump-result", ID: f.ID, Message: "请先取得当前终端的控制权"})
					}
				case "probe", "rtc-offer", "rtc-candidate", "rtc-trace", "rtc-path-offer", "rtc-path-promote", "rtc-path-close", "route-request", "route-commit":
					if f.Type == "rtc-offer" {
						f.RTCTraceRequested = nodeTraceAvailable.Load() && h.allowWindowsRTCTrace(a)
					}
					// Signaling shares this authenticated attachment. Its lifetime
					// remains the authority for any direct data channel as well.
					if len(f.ID) <= 64 && len(f.SDP) <= 60000 && len(f.Padding) <= 1024 && (f.Candidate == nil || (len(f.Candidate.Candidate) <= 2048 && (f.Candidate.SDPMid == nil || len(*f.Candidate.SDPMid) <= 256) && (f.Candidate.UsernameFragment == nil || len(*f.Candidate.UsernameFragment) <= 256))) {
						e = data.JSON(f)
					}
				case "resize":
					h.mu.Lock()
					controlling := h.controllers[t.ID] == a.id
					h.mu.Unlock()
					if !a.readonly && !controlling {
						continue
					}
					f.Cols = clampSize(f.Cols, 10, 500)
					f.Rows = clampSize(f.Rows, 3, 250)
					e = data.JSON(f)
				case "ack":
					if f.Bytes > 0 && f.Bytes <= 32768 {
						e = data.JSON(f)
					}
				}
			}
			if e != nil {
				errorsCh <- e
				return
			}
		}
	}()
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-errorsCh:
			return
		case <-ticker.C:
			var expiry int64
			if h.store.db.QueryRow("SELECT expires FROM logins WHERE hash=?", l.Hash).Scan(&expiry) != nil || expiry <= time.Now().Unix() {
				return
			}
		}
	}
}
