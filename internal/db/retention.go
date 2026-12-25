package db

import (
	"context"
	"fmt"
	"time"
)

// RetentionResult reports how many rows were pruned from each table.
type RetentionResult struct {
	TasksDeleted       int64 `json:"tasks_deleted"`
	TaskLogsDeleted    int64 `json:"task_logs_deleted"`
	AIAuditsDeleted    int64 `json:"ai_audits_deleted"`
	ScanHistoryDeleted int64 `json:"scan_history_deleted"`
	MetricsDeleted     int64 `json:"metrics_deleted"`
}

// PruneOldData deletes historical records older than retentionDays from
// tasks (terminal statuses only), task_logs, ai_tool_audit,
// file_security_history, and server_metrics_history.
func (d *DB) PruneOldData(ctx context.Context, retentionDays int) (*RetentionResult, error) {
	if retentionDays <= 0 {
		retentionDays = 30
	}
	cutoff := time.Now().UTC().AddDate(0, 0, -retentionDays)
	res := &RetentionResult{}

	// Prune task_logs belonging to old terminal tasks first.
	r, err := d.ExecContext(ctx, `
		DELETE FROM task_logs
		WHERE task_id IN (
			SELECT id FROM tasks
			WHERE status IN ('completed', 'failed', 'cancelled', 'rejected')
			  AND COALESCE(completed_at, created_at) < ?
		)
	`, cutoff)
	if err != nil {
		return nil, fmt.Errorf("prune task_logs: %w", err)
	}
	res.TaskLogsDeleted, _ = r.RowsAffected()

	r, err = d.ExecContext(ctx, `
		DELETE FROM tasks
		WHERE status IN ('completed', 'failed', 'cancelled', 'rejected')
		  AND COALESCE(completed_at, created_at) < ?
	`, cutoff)
	if err != nil {
		return nil, fmt.Errorf("prune tasks: %w", err)
	}
	res.TasksDeleted, _ = r.RowsAffected()

	r, err = d.ExecContext(ctx, `DELETE FROM ai_tool_audit WHERE executed_at < ?`, cutoff)
	if err != nil {
		return nil, fmt.Errorf("prune ai_tool_audit: %w", err)
	}
	res.AIAuditsDeleted, _ = r.RowsAffected()

	r, err = d.ExecContext(ctx, `DELETE FROM file_security_history WHERE created_at < ?`, cutoff)
	if err != nil {
		return nil, fmt.Errorf("prune file_security_history: %w", err)
	}
	res.ScanHistoryDeleted, _ = r.RowsAffected()

	r, err = d.ExecContext(ctx, `DELETE FROM server_metrics_history WHERE recorded_at < ?`, cutoff)
	if err != nil {
		return nil, fmt.Errorf("prune server_metrics_history: %w", err)
	}
	res.MetricsDeleted, _ = r.RowsAffected()

	return res, nil
}
