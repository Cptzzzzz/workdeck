package agent

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/time/rate"
	"workdeck/internal/protocol"
)

type Agent struct {
	accountMu         sync.Mutex
	codexInstallMu    sync.Mutex
	flows             map[string]*deviceFlow
	workspaceMutation sync.Mutex
	noticeMu          sync.Mutex
	historyMu         sync.Mutex
	historyCancels    map[string]context.CancelFunc
	goalMu            sync.Mutex
	goalResolutions   map[string]goalResolution
	identity          Identity
	key               ed25519.PrivateKey
	sessions          *Sessions
	version           string
	stateMu           sync.Mutex
	stateVersion      uint64
	inventoryMu       sync.Mutex
	controlMu         sync.Mutex
	controllers       map[string]string
	fileCommitOnce    sync.Once
	fileCommitGate    chan struct{}
	fileRateBytes     int
	hardwareMu        sync.RWMutex
	hardware          *protocol.NodeHardware
	fileRatesMu       sync.Mutex
	fileRates         map[string]*rate.Limiter
}

func (a *Agent) commitGate() chan struct{} {
	a.fileCommitOnce.Do(func() { a.fileCommitGate = make(chan struct{}, 1) })
	return a.fileCommitGate
}

func New(dir, version string) (*Agent, error) {
	fileRate, err := configuredFileRate(os.Getenv("WORKDECK_FILE_RATE_BYTES_PER_SEC"))
	if err != nil {
		return nil, err
	}
	identity, key, err := loadIdentity(dir)
	if err != nil {
		return nil, err
	}
	sessions, err := newSessions(dir)
	if err != nil {
		return nil, err
	}
	a := &Agent{identity: identity, key: key, sessions: sessions, version: version, fileRateBytes: fileRate}
	return a, nil
}
func (a *Agent) dial(path, ticket string) (*protocol.Socket, error) {
	url := "ws" + strings.TrimPrefix(a.identity.Hub, "http") + path
	headers := signedHeaders(a.identity, a.key, path)
	if ticket != "" {
		headers.Set("X-Workdeck-Ticket", ticket)
	}
	dialer := websocket.Dialer{HandshakeTimeout: 15 * time.Second, Proxy: nil}
	conn, res, err := dialer.Dial(url, headers)
	if err != nil {
		if res != nil {
			return nil, fmt.Errorf("connect: HTTP %d", res.StatusCode)
		}
		return nil, err
	}
	socket := &protocol.Socket{Conn: conn}
	socket.SetReadLiveness(1 << 20)
	return socket, nil
}
func (a *Agent) Run(ctx context.Context) error {
	a.cleanDeviceGrants()
	go a.hardwareLoop(ctx)
	go a.collectCodexNotices(ctx)
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return nil
		}
		started := time.Now()
		err := a.connected(ctx)
		if ctx.Err() != nil {
			return nil
		}
		log.Printf("Hub disconnected: %v; retrying in %s", err, backoff)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		if time.Since(started) > time.Minute {
			backoff = time.Second
		} else {
			backoff *= 2
			if backoff > 30*time.Second {
				backoff = 30 * time.Second
			}
		}
	}
}
func (a *Agent) inventory(ctx context.Context, socket *protocol.Socket) error {
	// A full inventory can involve many slow tmux calls. Serialize inventories
	// with each other, but do not block create/close while collecting one.
	a.inventoryMu.Lock()
	defer a.inventoryMu.Unlock()
	a.stateMu.Lock()
	version := a.stateVersion
	a.stateMu.Unlock()
	host, _ := os.Hostname()
	home, _ := os.UserHomeDir()
	sessions, snapshotErr := a.sessions.inventory(ctx)
	for i := range sessions {
		sessions[i].Codex = a.refineManagedGoal(sessions[i].ID, sessions[i].Codex)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if snapshotErr != nil {
		log.Printf("incomplete session inventory: %v", snapshotErr)
	}
	account, err := serviceUser()
	if err != nil {
		return err
	}
	message := protocol.Message{Type: "inventory", RunUser: account.Username, Hostname: host, Platform: runtime.GOOS + "/" + runtime.GOARCH, Home: home, Shell: a.sessions.shell, Version: a.version, Hardware: a.hardwareSnapshot(), Sessions: sessions, Complete: snapshotErr == nil, BootID: a.sessions.bootID, Capabilities: []string{"terminal-purge-v1", "directories", "full-inventory", "workspace-control-v1", "workspace-files-v1", "workspace-create-v1", "workspace-rename-v1", "workspace-delete-v1", "workspace-file-direct-v1", "workspace-watch-v1", "workspace-archive-v1", "workspace-pending-v1", "codex-hooks-v1", "managed-codex-v1", "codex-history-v1", "hardware-inventory-v1"}}
	message.Capabilities = append(message.Capabilities, "codex-cli-install-v1", "codex-cli-status-v1")
	if os.Getenv("WORKDECK_SSH") == "1" {
		message.Capabilities = append(message.Capabilities, "ssh-v1")
	}
	if _, err := exec.LookPath("codex"); err == nil {
		message.Capabilities = append(message.Capabilities, protocol.CodexAccountsCapability, protocol.CodexConversationCapability, protocol.CodexNativeJumpCapability)
	}
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	// A mutation result was sent after this snapshot began; never publish an
	// older snapshot after it. The mutation schedules a fresh inventory.
	if version != a.stateVersion {
		return nil
	}
	return socket.JSON(message)
}
func (a *Agent) connected(parent context.Context) error {
	socket, err := a.dial("/api/agent/control", "")
	if err != nil {
		return err
	}
	defer socket.Close()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	go func() { <-ctx.Done(); socket.Close() }()
	go socket.Heartbeat(ctx.Done())
	log.Printf("connected to %s as %s", a.identity.Hub, a.identity.Name)
	go func() {
		// The Hub can already send attachments as soon as this control socket
		// connects. Do not leave those requests waiting for the first full scan.
		if err := a.inventory(ctx, socket); err != nil {
			socket.Close()
			return
		}
		t := time.NewTicker(10 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := a.inventory(ctx, socket); err != nil {
					socket.Close()
					return
				}
			}
		}
	}()
	go a.watchCodexEvents(ctx, socket)
	go a.watchQuotaChanges(ctx, socket)
	go a.sendCodexNotices(ctx, socket)
	fileWorkers := newFileWorkerPool(a)
	defer fileWorkers.Close()
	var jobs sync.WaitGroup
	warmStarted := false
	lastMutation := make(chan struct{})
	close(lastMutation)
	workspaceSlots := make(chan struct{}, 8)
	fileSlots := make(chan struct{}, 16)
	sshSlots := make(chan struct{}, 16)
	defer func() { cancel(); jobs.Wait() }()
	for {
		var msg protocol.Message
		if err = socket.Conn.ReadJSON(&msg); err != nil {
			return err
		}
		switch msg.Type {
		case "ssh.attach":
			if os.Getenv("WORKDECK_SSH") != "1" {
				continue
			}
			select {
			case sshSlots <- struct{}{}:
			default:
				continue
			}
			jobs.Add(1)
			go func() { defer jobs.Done(); defer func() { <-sshSlots }(); _ = a.attachSSH(ctx, msg) }()
		case "codex.notice.ack":
			a.ackCodexNotice(msg.RequestID)
		case "hub.transport":
			if msg.WarmConnections > 0 && !warmStarted {
				warmStarted = true
				for i := 0; i < 2; i++ {
					jobs.Add(1)
					go func() { defer jobs.Done(); a.warmLoop(ctx, &jobs) }()
				}
			}
		case "codex.cli.status":
			jobs.Add(1)
			go func() {
				defer jobs.Done()
				status, e := inspectCodexCLI(ctx)
				result := protocol.Message{Type: "result", RequestID: msg.RequestID, CodexCLIStatus: status}
				if e != nil {
					result.Error = e.Error()
				}
				_ = socket.JSON(result)
			}()
		case "codex.cli.install":
			jobs.Add(1)
			go func() {
				defer jobs.Done()
				a.codexInstallMu.Lock()
				defer a.codexInstallMu.Unlock()
				job, stop := context.WithTimeout(ctx, 4*time.Minute)
				defer stop()
				version, e := installCodexCLI(job)
				result := protocol.Message{Type: "result", RequestID: msg.RequestID, Version: version}
				if e != nil {
					result.Error = e.Error()
				}
				_ = socket.JSON(result)
				if e == nil {
					_ = a.inventory(ctx, socket)
				}
			}()
		case "codex.install", "codex.remove":
			jobs.Add(1)
			go func() {
				defer jobs.Done()
				dir, e := filepath.Abs(a.sessions.dir)
				if e == nil {
					if msg.Type == "codex.install" {
						e = InstallCodexHooks(dir)
					} else {
						e = RemoveCodexHooks(dir)
					}
				}
				result := protocol.Message{Type: "result", RequestID: msg.RequestID}
				if e != nil {
					result.Error = e.Error()
				}
				_ = socket.JSON(result)
			}()
		case "file.attach":
			select {
			case fileSlots <- struct{}{}:
			default:
				continue
			}
			jobs.Add(1)
			go func() {
				defer jobs.Done()
				defer func() { <-fileSlots }()
				_ = a.attachFiles(ctx, fileWorkers, msg)
			}()
		case "workspace.register", "workspace.prepare", "workspace.commit", "workspace.abort", "workspace.status":
			select {
			case workspaceSlots <- struct{}{}:
			default:
				_ = socket.JSON(protocol.Message{Type: "result", RequestID: msg.RequestID, TerminalID: msg.TerminalID, ErrorCode: "BUSY", Error: "节点文件服务繁忙，请重试"})
				continue
			}
			jobs.Add(1)
			go func() {
				defer jobs.Done()
				defer func() { <-workspaceSlots }()
				jobCtx, stop := context.WithTimeout(ctx, 35*time.Second)
				defer stop()
				_ = socket.JSON(a.workspaceControl(jobCtx, fileWorkers, msg))
			}()
		case "attach":
			if !msg.ReadOnly {
				a.controlMu.Lock()
				if a.controllers == nil {
					a.controllers = map[string]string{}
				}
				a.controllers[msg.TerminalID] = msg.Ticket
				a.controlMu.Unlock()
			}
			if msg.Prepared {
				continue
			}
			jobs.Add(1)
			go func() {
				defer jobs.Done()
				if e := a.attach(ctx, msg); e != nil && ctx.Err() == nil {
					log.Printf("terminal attachment %s: %v", msg.TerminalID, e)
				}
			}()
		case "codex.account.login", "codex.account.status", "codex.account.cancel", "codex.account.quota", "codex.account.remove", "codex.account.clear":
			jobs.Add(1)
			go func() {
				defer jobs.Done()
				job, stop := context.WithTimeout(ctx, 32*time.Second)
				defer stop()
				_ = socket.JSON(a.accountCommand(parent, job, msg))
			}()
		case "codex.history.cancel":
			a.historyMu.Lock()
			stop := a.historyCancels[msg.RequestID]
			a.historyMu.Unlock()
			if stop != nil {
				stop()
			}
		case "codex.history", "codex.conversation":
			queryCtx, stop := context.WithTimeout(ctx, 9*time.Second)
			a.historyMu.Lock()
			if len(a.historyCancels) >= 4 {
				a.historyMu.Unlock()
				stop()
				_ = socket.JSON(protocol.Message{Type: "result", RequestID: msg.RequestID, Error: "节点正在读取其他对话，请稍后重试"})
				continue
			}
			if a.historyCancels == nil {
				a.historyCancels = map[string]context.CancelFunc{}
			}
			a.historyCancels[msg.RequestID] = stop
			a.historyMu.Unlock()
			jobs.Add(1)
			go func() {
				defer jobs.Done()
				defer func() { stop(); a.historyMu.Lock(); delete(a.historyCancels, msg.RequestID); a.historyMu.Unlock() }()
				result := protocol.Message{Type: "result", RequestID: msg.RequestID}
				var e error
				if msg.Type == "codex.conversation" {
					result.ConversationPage, e = a.sessions.conversation(queryCtx, msg.TerminalID, msg.ConversationQuery)
				} else {
					result.CodexHistory, e = ListCodexHistory(queryCtx, msg.Path, msg.CodexCursor)
				}
				if queryCtx.Err() == context.Canceled {
					return
				}
				if e != nil {
					result.Error = e.Error()
				}
				_ = socket.JSON(result)
			}()
		case "directories":
			jobs.Add(1)
			go func() {
				defer jobs.Done()
				ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
				defer cancel()
				listing, e := ListDirectories(ctx, msg.Path, msg.IncludeHidden)
				result := protocol.Message{Type: "result", RequestID: msg.RequestID, Directory: listing}
				if e != nil {
					result.Error = e.Error()
				}
				_ = socket.JSON(result)
			}()
		case "create", "close", "purge":
			// Preserve wire order if a deletion follows a slow creation.
			previous, finished := lastMutation, make(chan struct{})
			lastMutation = finished
			jobs.Add(1)
			go func() {
				defer jobs.Done()
				<-previous
				a.stateMu.Lock()
				result := protocol.Message{Type: "result", RequestID: msg.RequestID, TerminalID: msg.TerminalID}
				var t protocol.Session
				var e error
				if msg.Type == "create" {
					if msg.Session == nil || msg.Session.ID != msg.TerminalID {
						e = errors.New("invalid session specification")
					} else {
						t, e = a.sessions.Create(*msg.Session)
					}
				} else {
					t, e = a.purgeTerminal(ctx, fileWorkers, msg.TerminalID)
				}
				if e != nil {
					result.Error = e.Error()
					if t.State == "" || t.State == "creating" {
						t.State = "error"
						t.Error = e.Error()
					}
				}
				t.Launch = nil
				result.Session = &t
				a.stateVersion++
				_ = socket.JSON(result)
				a.stateMu.Unlock()
				close(finished)
				_ = a.inventory(ctx, socket)
			}()
		}
	}
}
func (a *Agent) attach(parent context.Context, msg protocol.Message) error {
	socket, err := a.dial("/api/agent/data", msg.Ticket)
	if err != nil {
		return err
	}
	defer socket.Close()
	return a.attachSocket(parent, msg, socket)
}

func (a *Agent) attachSocket(parent context.Context, msg protocol.Message, socket *protocol.Socket) error {
	cmd, err := a.sessions.AttachCommand(msg.TerminalID, msg.ReadOnly)
	if err != nil {
		_ = socket.JSON(protocol.Frame{Type: "error", Message: err.Error()})
		return err
	}
	f, err := startAttachment(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(parent)
	link := newTerminalLink(ctx, cancel, socket, a.sessions.dir)
	defer func() {
		cancel()
		link.close()
		socket.Close()
		stopAttachment(cmd, f)
	}()
	go func() { <-ctx.Done(); socket.Close(); _ = f.Close() }()
	go socket.Heartbeat(ctx.Done())
	ack := make(chan int, 128)
	errorsCh := make(chan error, 2)
	go func() {
		// A jump can scan older history while input ACKs and terminal output keep
		// flowing. A new keyboard gesture always wins over pending navigation.
		var jumpID string
		var stopJump context.CancelFunc
		var jumpInput sync.Mutex
		cancelJump := func() {
			if stopJump == nil {
				return
			}
			stopJump()
			jumpInput.Lock()
			jumpInput.Unlock()
			jumpID, stopJump = "", nil
		}
		defer cancelJump()
		for {
			var packet linkPacket
			select {
			case packet = <-link.incoming:
			case <-ctx.Done():
				return
			}
			kind, b := packet.kind, packet.data
			var e error
			if kind == websocket.BinaryMessage {
				if !a.isController(msg) || !link.accepts(packet.route) {
					continue
				}
				if len(b) > 32768 {
					errorsCh <- errors.New("input too large")
					return
				}
				cancelJump()
				_, e = f.Write(b)
			} else if kind == websocket.TextMessage {
				var frame protocol.Frame
				if json.Unmarshal(b, &frame) != nil {
					continue
				}
				switch frame.Type {
				case "codex-jump":
					if !protocol.ValidThreadID(frame.ID) || !frame.Jump.Valid() {
						continue
					}
					if !a.isController(msg) || !link.accepts(packet.route) {
						_ = socket.JSON(protocol.Frame{Type: "codex-jump-result", ID: frame.ID, Message: "请先取得当前终端的控制权"})
						continue
					}
					cancelJump()
					job, stop := context.WithTimeout(ctx, 30*time.Second)
					jumpID, stopJump = frame.ID, stop
					go func(request string, target *protocol.CodexJump) {
						defer stop()
						guard := func(apply func() error) error {
							jumpInput.Lock()
							defer jumpInput.Unlock()
							if job.Err() != nil {
								return job.Err()
							}
							if !a.isController(msg) {
								return errors.New("终端控制权已转移")
							}
							return apply()
						}
						err := a.sessions.jumpCodex(job, msg.TerminalID, request, target, guard)
						result := protocol.Frame{Type: "codex-jump-result", ID: request}
						switch {
						case ctx.Err() != nil:
							return
						case errors.Is(job.Err(), context.DeadlineExceeded):
							result.Message = "定位超时，可以重试或使用原生查找"
						case job.Err() != nil:
							result.Message = "本次定位已取消"
						case err != nil:
							result.Message = err.Error()
						}
						// Signaling stays on the authenticated relay even during a data-path switch.
						_ = socket.JSON(result)
					}(frame.ID, frame.Jump)
				case "codex-jump-cancel":
					if jumpID == frame.ID {
						cancelJump()
					}
				case "codex-find", "codex-latest":
					if a.isController(msg) && link.accepts(packet.route) {
						cancelJump()
						a.sessions.navigateCodex(msg.TerminalID, frame.Type == "codex-find")
					}
				case "scroll-exit":
					if a.isController(msg) && link.accepts(packet.route) {
						cancelJump()
						e = a.sessions.leaveHistory(msg.TerminalID)
					}
				case "rtc-offer":
					if packet.route == "relay" {
						link.negotiate(frame.SDP, frame.RTCTrickle, frame.RTCDiagnostics, frame.RTCTraceRequested)
					}
				case "rtc-candidate":
					if packet.route == "relay" && frame.Candidate != nil {
						link.addRemoteCandidate(*frame.Candidate)
					}
				case "rtc-path-offer":
					if packet.route == "relay" {
						link.offerAlternative(frame)
					}
				case "rtc-path-promote":
					if packet.route == "relay" {
						link.promoteAlternative(frame.ID)
					}
				case "rtc-path-close":
					if packet.route == "relay" {
						link.closeAlternative(frame.ID)
					}
				case "rtc-trace":
					if packet.route == "relay" && frame.BrowserTrace != nil {
						link.recordBrowserTrace(*frame.BrowserTrace)
					}
				case "probe":
					e = link.probe(packet.route, frame)
				case "route-request":
					e = link.requestRoute(packet.route, frame)
				case "route-commit":
					e = link.commitRoute(packet.route, frame)
				case "resize":
					{
						if !link.accepts(packet.route) {
							continue
						}
						cols, rows := frame.Cols, frame.Rows
						if cols < 10 {
							cols = 10
						}
						if cols > 500 {
							cols = 500
						}
						if rows < 3 {
							rows = 3
						}
						if rows > 250 {
							rows = 250
						}
						e = resizeAttachment(f, cols, rows)
						if e == nil && a.isController(msg) {
							// Set the pane's canonical size explicitly: old tmux versions do not
							// support latest/ignore-size, and viewers must never resize a TUI.
							_, e = a.sessions.tmuxRun(msg.TerminalID, "resize-window", "-t", "main", "-x", strconv.Itoa(int(cols)), "-y", strconv.Itoa(int(rows)))
						}
					}
				case "ack":
					if frame.Bytes > 0 && frame.Bytes <= 32768 {
						select {
						case ack <- frame.Bytes:
						case <-ctx.Done():
							return
						}
					}
				}
			}
			if e != nil {
				errorsCh <- e
				return
			}
		}
	}()
	go func() {
		buf := make([]byte, 16384)
		outstanding := 0
		for {
			for {
				select {
				case n := <-ack:
					outstanding -= n
					if outstanding < 0 {
						outstanding = 0
					}
				default:
					goto drained
				}
			}
		drained:
			for outstanding >= 256*1024 {
				select {
				case n := <-ack:
					outstanding -= n
				case <-ctx.Done():
					return
				case <-time.After(12 * time.Second):
					errorsCh <- errors.New("browser too slow; reconnect to redraw")
					return
				}
			}
			n, e := f.Read(buf)
			if n > 0 {
				if e2 := link.write(websocket.BinaryMessage, buf[:n]); e2 != nil {
					errorsCh <- e2
					return
				}
				outstanding += n
			}
			if e != nil {
				errorsCh <- e
				return
			}
		}
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err = <-errorsCh:
		return err
	}
}
