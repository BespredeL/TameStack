package db

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestPruneOldData(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer d.Close()

	ctx := context.Background()
	old := time.Now().UTC().AddDate(0, 0, -45)
	recent := time.Now().UTC().AddDate(0, 0, -2)

	// Old completed task (should be pruned) + active old task (must remain).
	if _, err := d.ExecContext(ctx, `
		INSERT INTO tasks (id, operation_type, title, status, created_at, completed_at)
		VALUES ('t_old', 'diag', 'old', 'completed', ?, ?),
		       ('t_active', 'diag', 'active', 'running', ?, NULL),
		       ('t_new', 'diag', 'new', 'completed', ?, ?)
	`, old, old, old, recent, recent); err != nil {
		t.Fatalf("insert tasks: %v", err)
	}
	if _, err := d.ExecContext(ctx, `
		INSERT INTO task_logs (task_id, level, message, created_at)
		VALUES ('t_old', 'INFO', 'bye', ?), ('t_active', 'INFO', 'keep', ?)
	`, old, old); err != nil {
		t.Fatalf("insert task_logs: %v", err)
	}
	if _, err := d.ExecContext(ctx, `
		INSERT INTO ai_tool_audit (id, conversation_id, message_id, tool_name, arguments_json, risk_level, approved, executed_at, execution_duration_ms, success, error_message)
		VALUES ('a_old', 'c1', 'm1', 't', '{}', 'safe', 0, ?, 10, 1, ''),
		       ('a_new', 'c1', 'm2', 't', '{}', 'safe', 0, ?, 10, 1, '')
	`, old, recent); err != nil {
		t.Fatalf("insert ai_tool_audit: %v", err)
	}
	if _, err := d.ExecContext(ctx, `
		INSERT INTO server_metrics_history (server_id, cpu_percent, ram_percent, disk_percent, recorded_at)
		VALUES ('s1', 10, 20, 30, ?), ('s1', 50, 60, 70, ?)
	`, old, recent); err != nil {
		t.Fatalf("insert metrics: %v", err)
	}

	res, err := d.PruneOldData(ctx, 30)
	if err != nil {
		t.Fatalf("PruneOldData: %v", err)
	}
	if res.TasksDeleted != 1 || res.TaskLogsDeleted != 1 || res.AIAuditsDeleted != 1 || res.MetricsDeleted != 1 {
		t.Fatalf("unexpected prune result: %+v", res)
	}

	var remaining int
	_ = d.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks`).Scan(&remaining)
	if remaining != 2 {
		t.Fatalf("expected 2 remaining tasks, got %d", remaining)
	}
}
