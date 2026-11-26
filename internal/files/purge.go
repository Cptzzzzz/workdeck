package files

import (
	"context"
	"errors"
	"os"
	"path/filepath"
)

// WorkspaceIDs is used only on the Agent's private worker pipe.
func (e *Engine) WorkspaceIDs(ctx context.Context, terminal string) ([]string, error) {
	if !validID(terminal) {
		return nil, fail("INVALID_ID", "终端标识无效")
	}
	rows, err := e.db.QueryContext(ctx, "SELECT id FROM workspaces WHERE terminal_id=?", terminal)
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

func (e *Engine) HasWorkspaces(ctx context.Context) (bool, error) {
	var present bool
	err := e.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM workspaces)").Scan(&present)
	return present, err
}

func (e *Engine) PurgeWorkspace(ctx context.Context, id, terminal string) error {
	e.commit.Lock()
	defer e.commit.Unlock()
	spec, err := e.WorkspaceIdentity(ctx, id, terminal)
	if err != nil {
		return err
	}
	rows, err := e.db.QueryContext(ctx, "SELECT "+operationColumns+" FROM operations WHERE workspace_id=?", id)
	if err != nil {
		return err
	}
	var operations []operationRecord
	for rows.Next() {
		rec, err := scanOperation(rows)
		if err != nil {
			rows.Close()
			return err
		}
		operations = append(operations, rec)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, rec := range operations {
		if !validID(rec.ID) {
			return fail("INVALID_ID", "写入记录标识无效")
		}
		if err := os.Remove(filepath.Join(e.dir, "history", rec.ID+".bak")); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if rec.Revision == spec.Revision && rec.temporary != "" && rec.State != "committed" && rec.State != "aborted" {
			r, release, err := e.acquire(ctx, id, spec.Revision)
			if err != nil {
				return err
			}
			err = e.removeTemporary(r, rec)
			release()
			if err != nil {
				return err
			}
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	root := e.roots[id]
	if root != nil {
		// A stream may still be winding down after its Hub connection was revoked.
		if !root.mu.TryLock() {
			return fail("BUSY", "等待文件连接释放")
		}
		defer root.mu.Unlock()
	}
	tx, err := e.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, query := range []string{
		"DELETE FROM delete_items WHERE operation_id IN (SELECT id FROM mutations WHERE workspace_id=?)",
		"DELETE FROM mutations WHERE workspace_id=?", "DELETE FROM operations WHERE workspace_id=?",
		"DELETE FROM root_changes WHERE workspace_id=?", "DELETE FROM workspaces WHERE id=?",
	} {
		if _, err = tx.ExecContext(ctx, query, id); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if root != nil {
		delete(e.roots, id)
		root.root.Close()
	}
	return nil
}
