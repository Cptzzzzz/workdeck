package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"

	"github.com/creack/pty"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"workdeck/internal/protocol"
	"workdeck/internal/sshstream"
)

func (a *Agent) attachSSH(parent context.Context, msg protocol.Message) error {
	if !validID(msg.Ticket) {
		return errors.New("invalid SSH ticket")
	}
	signer, err := ssh.NewSignerFromKey(a.key)
	if err != nil {
		return err
	}
	account, err := serviceUser()
	if err != nil {
		return err
	}
	socket, err := a.dial("/api/agent/ssh", msg.Ticket)
	if err != nil {
		return err
	}
	defer socket.Close()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	go func() { <-ctx.Done(); socket.Close() }()
	done := make(chan struct{})
	defer close(done)
	go socket.Heartbeat(done)
	server := &ssh.ServerConfig{NoClientAuth: true, NoClientAuthCallback: func(conn ssh.ConnMetadata) (*ssh.Permissions, error) {
		if conn.User() != account.Username {
			return nil, fmt.Errorf("node runs as %s", account.Username)
		}
		return nil, nil
	}}
	server.AddHostKey(signer)
	conn, channels, requests, err := ssh.NewServerConn(&sshstream.Conn{Socket: socket.Conn}, server)
	if err != nil {
		return err
	}
	defer conn.Close()
	go ssh.DiscardRequests(requests)
	var jobs sync.WaitGroup
	defer func() { cancel(); conn.Close(); jobs.Wait() }()
	for ch := range channels {
		if ch.ChannelType() != "session" {
			_ = ch.Reject(ssh.UnknownChannelType, "only session channels are supported")
			continue
		}
		channel, reqs, err := ch.Accept()
		if err != nil {
			continue
		}
		jobs.Add(1)
		go func() { defer jobs.Done(); a.serveSSHSession(ctx, channel, reqs) }()
	}
	return nil
}

type sshPTYRequest struct {
	Term                      string
	Cols, Rows, Width, Height uint32
	Modes                     string
}
type sshSize struct{ Cols, Rows, Width, Height uint32 }

func (a *Agent) serveSSHSession(ctx context.Context, channel ssh.Channel, reqs <-chan *ssh.Request) {
	defer channel.Close()
	var command *exec.Cmd
	var terminal *os.File
	var term string
	var size sshSize
	var env []string
	finished := make(chan struct{})
	started := false
	defer func() {
		if terminal != nil {
			terminal.Close()
		}
	}()
	for {
		select {
		case <-ctx.Done():
			if command != nil && command.Process != nil {
				_ = syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
				_ = command.Process.Kill()
			}
			return
		case <-finished:
			return
		case req, ok := <-reqs:
			if !ok {
				if command != nil && command.Process != nil {
					_ = syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
					_ = command.Process.Kill()
				}
				return
			}
			accepted := false
			var afterReply func()
			switch req.Type {
			case "env":
				var v struct{ Name, Value string }
				if !started && ssh.Unmarshal(req.Payload, &v) == nil && v.Name == "LANG" && len(v.Value) < 128 {
					env = append(env, "LANG="+v.Value)
					accepted = true
				}
			case "pty-req":
				var v sshPTYRequest
				if !started && ssh.Unmarshal(req.Payload, &v) == nil && v.Cols <= 65535 && v.Rows <= 65535 && len(v.Term) <= 128 {
					term = v.Term
					if term == "" {
						term = "xterm"
					}
					if v.Cols == 0 {
						v.Cols = 80
					}
					if v.Rows == 0 {
						v.Rows = 24
					}
					size = sshSize{v.Cols, v.Rows, v.Width, v.Height}
					accepted = true
				}
			case "window-change":
				var v sshSize
				if ssh.Unmarshal(req.Payload, &v) == nil && terminal != nil && v.Cols > 0 && v.Rows > 0 && v.Cols <= 65535 && v.Rows <= 65535 {
					accepted = pty.Setsize(terminal, &pty.Winsize{Cols: uint16(v.Cols), Rows: uint16(v.Rows)}) == nil
				}
			case "shell", "exec", "subsystem":
				if started {
					break
				}
				if req.Type == "subsystem" {
					var v struct{ Name string }
					if ssh.Unmarshal(req.Payload, &v) != nil || v.Name != "sftp" {
						break
					}
					started = true
					accepted = true
					afterReply = func() {
						go func() {
							defer close(finished)
							home, _ := os.UserHomeDir()
							server, err := sftp.NewServer(channel, sftp.WithServerWorkingDirectory(home))
							if err == nil {
								err = server.Serve()
							}
							code := uint32(0)
							if err != nil && err != io.EOF {
								code = 1
							}
							_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{code}))
						}()
					}
					break
				}
				args := []string{"-l"}
				if req.Type == "exec" {
					var v struct{ Command string }
					if ssh.Unmarshal(req.Payload, &v) != nil {
						break
					}
					args = []string{"-c", v.Command}
				}
				command = exec.CommandContext(ctx, a.sessions.shell, args...)
				home, _ := os.UserHomeDir()
				if home != "" {
					command.Dir = home
				}
				command.Env = append(os.Environ(), env...)
				if term != "" {
					command.Env = append(command.Env, "TERM="+term)
					terminal, _ = pty.StartWithSize(command, &pty.Winsize{Cols: uint16(size.Cols), Rows: uint16(size.Rows)})
				} else {
					command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
					input, err := command.StdinPipe()
					if err != nil {
						command = nil
						break
					}
					command.Stdout = channel
					command.Stderr = channel.Stderr()
					err = command.Start()
					if err != nil {
						command = nil
						break
					}
					go func() { _, _ = io.Copy(input, channel); _ = input.Close() }()
				}
				if term != "" && terminal == nil {
					command = nil
					break
				}
				started = true
				accepted = true
				var ptyOutputDone <-chan struct{}
				if terminal != nil {
					outputDone := make(chan struct{})
					ptyOutputDone = outputDone
					go io.Copy(terminal, channel)
					go func() { defer close(outputDone); _, _ = io.Copy(channel, terminal) }()
				}
				afterReply = func() {
					go func(cmd *exec.Cmd) {
						err := cmd.Wait()
						if ptyOutputDone != nil {
							<-ptyOutputDone
						}
						code := uint32(0)
						if err != nil {
							code = 1
							var exit *exec.ExitError
							if errors.As(err, &exit) && exit.ExitCode() >= 0 {
								code = uint32(exit.ExitCode())
							}
						}
						_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{code}))
						close(finished)
					}(command)
				}
			}
			if req.WantReply {
				_ = req.Reply(accepted, nil)
			}
			if afterReply != nil {
				afterReply()
			}
		}
	}
}
