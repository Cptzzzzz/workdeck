// Package fileworker serves a private, bounded RPC stream for one OS account.
// It does not listen on a network socket or manage terminal processes.
package fileworker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"workdeck/internal/files"
)

const maxRequest = 64 << 10

type request struct {
	ID          string          `json:"id"`
	Method      string          `json:"method"`
	WorkspaceID string          `json:"workspace_id,omitempty"`
	Revision    int64           `json:"root_revision,omitempty"`
	Params      json.RawMessage `json:"params,omitempty"`
}

type response struct {
	ID     string       `json:"id"`
	Result any          `json:"result,omitempty"`
	Error  *files.Error `json:"error,omitempty"`
}

type Server struct {
	engine        *files.Engine
	mu            sync.Mutex
	readers       map[string]readHandle
	watches       map[string]watchHandle
	snapshots     map[string]directorySnapshot
	snapshotBytes int
	closing       bool
	active        map[string]*activeRequest
	writeMu       sync.Mutex
	workers       sync.WaitGroup
	slots         chan struct{}
	watchSlots    chan struct{}
}

type readHandle struct {
	workspace string
	revision  int64
	reader    *files.Reader
}
type watchHandle struct {
	workspace string
	revision  int64
	watch     *files.DirectoryWatch
}

type activeRequest struct {
	stop context.CancelFunc
	done chan struct{}
}

func New(engine *files.Engine) *Server {
	return &Server{engine: engine, readers: make(map[string]readHandle), watches: make(map[string]watchHandle), snapshots: make(map[string]directorySnapshot), active: make(map[string]*activeRequest), slots: make(chan struct{}, 16), watchSlots: make(chan struct{}, 32)}
}

func (s *Server) Serve(ctx context.Context, input io.Reader, output io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer func() {
		cancel()
		// The peer has detached; unblock any response writer before waiting.
		if closer, ok := output.(io.Closer); ok {
			_ = closer.Close()
		}
		s.mu.Lock()
		s.closing = true
		readers := s.readers
		s.readers = make(map[string]readHandle)
		watches := s.watches
		s.watches = make(map[string]watchHandle)
		s.mu.Unlock()
		for _, handle := range readers {
			_ = handle.reader.Close()
		}
		for _, handle := range watches {
			_ = handle.watch.Close()
		}
		s.workers.Wait()
	}()
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 4096), maxRequest)
	for scanner.Scan() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var req request
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil || req.ID == "" || len(req.ID) > 128 || len(req.Method) > 64 {
			return errors.New("invalid file worker request")
		}
		if req.Method == "request.cancel" {
			var p struct {
				Target string `json:"target"`
			}
			if decode(req.Params, &p) != nil || p.Target == "" || len(p.Target) > 128 {
				return errors.New("invalid cancellation")
			}
			s.mu.Lock()
			target := s.active[p.Target]
			s.mu.Unlock()
			if target != nil {
				target.stop()
			}
			s.workers.Add(1)
			go func() {
				defer s.workers.Done()
				if target != nil {
					select {
					case <-target.done:
					case <-ctx.Done():
						return
					}
				}
				_ = s.write(output, response{ID: req.ID})
			}()
			continue
		}
		callCtx, stop := context.WithTimeout(ctx, 30*time.Second)
		s.mu.Lock()
		if s.active[req.ID] != nil {
			s.mu.Unlock()
			stop()
			return errors.New("duplicate active request ID")
		}
		active := &activeRequest{stop: stop, done: make(chan struct{})}
		s.active[req.ID] = active
		s.mu.Unlock()
		// Watch waits have a separate bounded pool so they cannot starve file
		// reads, saves or root changes when several browsers are connected.
		slots := s.slots
		if req.Method == "watch.poll" {
			slots = s.watchSlots
		}
		// Cleanup cannot be starved by blocked root-change requests.
		cleanup := req.Method == "read.close" || req.Method == "watch.close"
		if !cleanup {
			select {
			case slots <- struct{}{}:
			default:
				stop()
				s.mu.Lock()
				delete(s.active, req.ID)
				s.mu.Unlock()
				close(active.done)
				if err := s.write(output, response{ID: req.ID, Error: &files.Error{Code: "BUSY", Message: "文件服务繁忙，请稍后重试"}}); err != nil {
					return err
				}
				continue
			}
		}
		s.workers.Add(1)
		go func() {
			defer s.workers.Done()
			defer func() {
				s.mu.Lock()
				delete(s.active, req.ID)
				s.mu.Unlock()
				close(active.done)
				if !cleanup {
					<-slots
				}
			}()
			defer stop()
			result, err := s.dispatch(callCtx, req)
			res := response{ID: req.ID, Result: result}
			if err != nil {
				var detail *files.Error
				if errors.As(err, &detail) {
					res.Error = detail
				} else if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					res.Error = &files.Error{Code: "CANCELED", Message: "文件操作已取消或超时"}
				} else {
					res.Error = &files.Error{Code: "IO_ERROR", Message: "文件操作失败，请检查节点权限或存储状态"}
				}
			}
			if err := s.write(output, res); err != nil {
				cancel()
				if closer, ok := input.(io.Closer); ok {
					_ = closer.Close()
				}
			}
		}()
	}
	return scanner.Err()
}

func (s *Server) write(output io.Writer, res response) error {
	data, err := json.Marshal(res)
	if err != nil {
		return err
	}
	if len(data) >= maxRequest {
		return fmt.Errorf("file worker response exceeds limit")
	}
	data = append(data, '\n')
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	n, err := output.Write(data)
	if err == nil && n != len(data) {
		return io.ErrShortWrite
	}
	return err
}

func decode(raw json.RawMessage, value any) error {
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return &files.Error{Code: "INVALID_REQUEST", Message: "文件请求参数无效"}
	}
	if decoder.Decode(&struct{}{}) != io.EOF {
		return &files.Error{Code: "INVALID_REQUEST", Message: "文件请求参数无效"}
	}
	return nil
}

func (s *Server) dispatch(ctx context.Context, r request) (any, error) {
	switch r.Method {
	case "terminal.purge":
		var p struct {
			TerminalID string `json:"terminal_id"`
		}
		if err := decode(r.Params, &p); err != nil {
			return nil, err
		}
		ids, err := s.engine.WorkspaceIDs(ctx, p.TerminalID)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			s.mu.Lock()
			for key, h := range s.readers {
				if h.workspace == id {
					h.reader.Close()
					delete(s.readers, key)
				}
			}
			for key, h := range s.watches {
				if h.workspace == id {
					h.watch.Close()
					delete(s.watches, key)
				}
			}
			for key, snapshot := range s.snapshots {
				if snapshot.workspace == id {
					s.snapshotBytes -= snapshot.size
					delete(s.snapshots, key)
				}
			}
			s.mu.Unlock()
			if err = s.engine.PurgeWorkspace(ctx, id, p.TerminalID); err != nil {
				return nil, err
			}
		}
		remaining, err := s.engine.HasWorkspaces(ctx)
		return map[string]bool{"idle": !remaining}, err
	case "workspace.register":
		var p files.Workspace
		if err := decode(r.Params, &p); err != nil {
			return nil, err
		}
		return s.engine.RegisterWorkspace(ctx, p)
	case "workspace.identity":
		var p struct {
			TerminalID string `json:"terminal_id"`
		}
		if err := decode(r.Params, &p); err != nil {
			return nil, err
		}
		return s.engine.WorkspaceIdentity(ctx, r.WorkspaceID, p.TerminalID)
	case "workspace.prepare":
		var p struct {
			OpID string `json:"op_id"`
			Root string `json:"root_path"`
		}
		if err := decode(r.Params, &p); err != nil {
			return nil, err
		}
		return s.engine.PrepareRootChange(ctx, r.WorkspaceID, r.Revision, p.OpID, p.Root)
	case "workspace.commit", "workspace.abort", "workspace.status":
		var p struct {
			OpID string `json:"op_id"`
		}
		if err := decode(r.Params, &p); err != nil {
			return nil, err
		}
		switch r.Method {
		case "workspace.commit":
			return s.engine.CommitRootChange(ctx, r.WorkspaceID, p.OpID)
		case "workspace.abort":
			return s.engine.AbortRootChange(ctx, r.WorkspaceID, p.OpID)
		default:
			return s.engine.RootChangeStatus(ctx, r.WorkspaceID, p.OpID)
		}
	case "directory.list":
		var p struct {
			Path     string `json:"path"`
			Hidden   bool   `json:"hidden"`
			Filter   string `json:"filter"`
			Snapshot string `json:"snapshot,omitempty"`
			Offset   int    `json:"offset,omitempty"`
		}
		if err := decode(r.Params, &p); err != nil {
			return nil, err
		}
		return s.listPage(ctx, r, directoryQuery{Path: p.Path, Hidden: p.Hidden, Filter: p.Filter, Snapshot: p.Snapshot, Offset: p.Offset})
	case "watch.open", "watch.set", "watch.poll", "watch.close":
		return s.dispatchWatch(ctx, r)
	case "directory.create":
		var p struct {
			OpID string `json:"op_id"`
			Path string `json:"path"`
		}
		if err := decode(r.Params, &p); err != nil {
			return nil, err
		}
		return s.engine.CreateDirectory(ctx, r.WorkspaceID, r.Revision, p.OpID, p.Path)
	case "entry.rename":
		var p struct {
			OpID    string `json:"op_id"`
			Source  string `json:"source"`
			Target  string `json:"target"`
			Version string `json:"version"`
		}
		if err := decode(r.Params, &p); err != nil {
			return nil, err
		}
		return s.engine.Rename(ctx, r.WorkspaceID, r.Revision, p.OpID, p.Source, p.Target, p.Version)
	case "entry.delete.prepare":
		var p struct {
			OpID      string `json:"op_id"`
			Path      string `json:"path"`
			Version   string `json:"version"`
			Recursive bool   `json:"recursive"`
		}
		if err := decode(r.Params, &p); err != nil {
			return nil, err
		}
		return s.engine.PrepareDelete(ctx, r.WorkspaceID, r.Revision, p.OpID, p.Path, p.Version, p.Recursive)
	case "entry.delete.commit", "entry.delete.cancel", "entry.delete.status":
		var p struct {
			OpID string `json:"op_id"`
		}
		if err := decode(r.Params, &p); err != nil {
			return nil, err
		}
		switch r.Method {
		case "entry.delete.commit":
			return s.engine.CommitDelete(ctx, r.WorkspaceID, r.Revision, p.OpID)
		case "entry.delete.cancel":
			return s.engine.CancelDelete(ctx, r.WorkspaceID, r.Revision, p.OpID)
		default:
			return s.engine.DeleteStatus(ctx, r.WorkspaceID, r.Revision, p.OpID)
		}
	case "entry.delete.outcomes":
		var p struct {
			OpID   string `json:"op_id"`
			Offset int    `json:"offset"`
			Limit  int    `json:"limit"`
		}
		if err := decode(r.Params, &p); err != nil {
			return nil, err
		}
		items, next, err := s.engine.DeleteOutcomes(ctx, r.WorkspaceID, r.Revision, p.OpID, p.Offset, p.Limit)
		if err != nil {
			return nil, err
		}
		return struct {
			Items []files.DeleteOutcome `json:"items"`
			Next  int                   `json:"next"`
		}{items, next}, nil
	case "operation.pending.list":
		var p struct {
			Offset int `json:"offset"`
		}
		if err := decode(r.Params, &p); err != nil {
			return nil, err
		}
		return s.engine.PendingWrites(ctx, r.WorkspaceID, r.Revision, p.Offset)
	case "operation.pending.cancel":
		var p struct {
			OpID      string `json:"op_id"`
			State     string `json:"state"`
			Offset    int64  `json:"offset"`
			UpdatedAt int64  `json:"updated_at"`
		}
		if err := decode(r.Params, &p); err != nil {
			return nil, err
		}
		return s.engine.CancelPendingWrite(ctx, r.WorkspaceID, r.Revision, p.OpID, p.State, p.Offset, p.UpdatedAt)
	case "operation.status":
		var p struct {
			OpID string `json:"op_id"`
		}
		if err := decode(r.Params, &p); err != nil {
			return nil, err
		}
		result, err := s.engine.Status(ctx, r.WorkspaceID, r.Revision, p.OpID)
		if files.ErrorCode(err) == "OPERATION_NOT_FOUND" {
			return s.engine.MutationStatus(ctx, r.WorkspaceID, r.Revision, p.OpID)
		}
		return result, err
	case "operation.archive.status":
		var p struct {
			OpID             string `json:"op_id"`
			PreviousRevision int64  `json:"previous_revision"`
		}
		if err := decode(r.Params, &p); err != nil {
			return nil, err
		}
		return s.engine.ArchivedOperationStatus(ctx, r.WorkspaceID, r.Revision, p.PreviousRevision, p.OpID)
	case "operation.archive.delete.outcomes":
		var p struct {
			OpID             string `json:"op_id"`
			PreviousRevision int64  `json:"previous_revision"`
			Offset           int    `json:"offset"`
			Limit            int    `json:"limit"`
		}
		if err := decode(r.Params, &p); err != nil {
			return nil, err
		}
		items, next, err := s.engine.ArchivedDeleteOutcomes(ctx, r.WorkspaceID, r.Revision, p.PreviousRevision, p.OpID, p.Offset, p.Limit)
		if err != nil {
			return nil, err
		}
		return struct {
			Items []files.DeleteOutcome `json:"items"`
			Next  int                   `json:"next"`
		}{items, next}, nil
	case "file.stat":
		var p struct {
			Path string `json:"path"`
		}
		if err := decode(r.Params, &p); err != nil {
			return nil, err
		}
		return s.engine.Stat(ctx, r.WorkspaceID, r.Revision, p.Path)
	case "read.open":
		var p struct {
			Handle  string `json:"handle"`
			Path    string `json:"path"`
			Version string `json:"version"`
		}
		if err := decode(r.Params, &p); err != nil {
			return nil, err
		}
		if p.Handle == "" || len(p.Handle) > 128 {
			return nil, &files.Error{Code: "INVALID_REQUEST", Message: "文件读取标识无效"}
		}
		reader, err := s.engine.OpenRead(ctx, r.WorkspaceID, r.Revision, p.Path, p.Version)
		if err != nil {
			return nil, err
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if _, exists := s.readers[p.Handle]; exists || s.closing || ctx.Err() != nil || len(s.readers) >= 32 {
			reader.Close()
			return nil, &files.Error{Code: "BUSY", Message: "打开的文件读取过多或标识重复"}
		}
		s.readers[p.Handle] = readHandle{workspace: r.WorkspaceID, revision: r.Revision, reader: reader}
		return reader.Metadata, nil
	case "read.chunk":
		var p struct {
			Handle string `json:"handle"`
			Offset int64  `json:"offset"`
			Length int    `json:"length"`
		}
		if err := decode(r.Params, &p); err != nil {
			return nil, err
		}
		s.mu.Lock()
		handle, ok := s.readers[p.Handle]
		s.mu.Unlock()
		if !ok {
			return nil, &files.Error{Code: "NOT_FOUND", Message: "文件读取已关闭"}
		}
		if handle.workspace != r.WorkspaceID || handle.revision != r.Revision {
			return nil, &files.Error{Code: "OPERATION_SCOPE", Message: "文件读取不属于当前工作区修订"}
		}
		return handle.reader.ReadAt(ctx, p.Offset, p.Length)
	case "read.close":
		var p struct {
			Handle string `json:"handle"`
		}
		if err := decode(r.Params, &p); err != nil {
			return nil, err
		}
		s.mu.Lock()
		handle, ok := s.readers[p.Handle]
		if ok && (handle.workspace != r.WorkspaceID || handle.revision != r.Revision) {
			s.mu.Unlock()
			return nil, &files.Error{Code: "OPERATION_SCOPE", Message: "文件读取不属于当前工作区修订"}
		}
		delete(s.readers, p.Handle)
		s.mu.Unlock()
		if ok {
			return nil, handle.reader.Close()
		}
		return nil, nil
	case "write.begin":
		var p struct {
			OpID string          `json:"op_id"`
			Spec files.WriteSpec `json:"spec"`
		}
		if err := decode(r.Params, &p); err != nil {
			return nil, err
		}
		return s.engine.BeginWrite(ctx, r.WorkspaceID, r.Revision, p.OpID, p.Spec)
	case "write.chunk":
		var p struct {
			OpID   string `json:"op_id"`
			Offset int64  `json:"offset"`
			Data   []byte `json:"data"`
		}
		if err := decode(r.Params, &p); err != nil {
			return nil, err
		}
		return s.engine.Append(ctx, r.WorkspaceID, r.Revision, p.OpID, p.Offset, p.Data)
	case "write.commit", "write.abort", "write.status":
		var p struct {
			OpID string `json:"op_id"`
		}
		if err := decode(r.Params, &p); err != nil {
			return nil, err
		}
		switch r.Method {
		case "write.commit":
			return s.engine.Commit(ctx, r.WorkspaceID, r.Revision, p.OpID)
		case "write.abort":
			return s.engine.Abort(ctx, r.WorkspaceID, r.Revision, p.OpID)
		default:
			return s.engine.Status(ctx, r.WorkspaceID, r.Revision, p.OpID)
		}
	default:
		return nil, &files.Error{Code: "UNKNOWN_OPERATION", Message: "不支持此文件操作"}
	}
}

// Run owns the engine for this process; callers control the input lifetime.
func Run(ctx context.Context, dir string, input io.Reader, output io.Writer) error {
	engine, err := files.Open(dir)
	if err != nil {
		return err
	}
	defer engine.Close()
	return New(engine).Serve(ctx, input, output)
}
