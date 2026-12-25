package tasks

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"tamestack/internal/db"
	"tamestack/internal/testutil"
)

func TestSubmitPreservesJSONStructureWhenRedactingSecrets(t *testing.T) {
	tmpDir := testutil.Workspace(t)
	database, err := db.Open(filepath.Join(tmpDir, "payload_redaction.db"))
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	defer database.Close()

	engine := NewEngine(database, 1)
	engine.RegisterHandler("payload_test", func(context.Context, *db.TaskRecord, TaskLogger) (string, error) {
		return "ok", nil
	})

	input := `{"password":"secret with spaces","proposed_content":"# keep password = literal-value unchanged"}`
	task, err := engine.Submit("", "payload_test", "Payload redaction", input)
	if err != nil {
		t.Fatalf("submit task: %v", err)
	}

	if !json.Valid([]byte(task.Payload)) {
		t.Fatalf("submitted task payload is not valid JSON: %s", task.Payload)
	}

	var payload map[string]any
	if err := json.Unmarshal([]byte(task.Payload), &payload); err != nil {
		t.Fatalf("unmarshal task payload: %v", err)
	}
	if payload["proposed_content"] != "# keep password = literal-value unchanged" {
		t.Errorf("task configuration content was modified: %q", payload["proposed_content"])
	}
	if payload["password"] == "secret with spaces" {
		t.Error("password was not redacted from persisted task payload")
	}
}

func TestExecuteTaskDoesNotStartAfterCancellationBeforeWorkerRegistration(t *testing.T) {
	tmpDir := testutil.Workspace(t)
	database, err := db.Open(filepath.Join(tmpDir, "cancel_race.db"))
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	defer database.Close()

	engine := NewEngine(database, 1)
	started := false
	engine.RegisterHandler("cancel_race_test", func(context.Context, *db.TaskRecord, TaskLogger) (string, error) {
		started = true
		return "unexpected", nil
	})

	task, err := engine.Submit("", "cancel_race_test", "Cancel race", "{}")
	if err != nil {
		t.Fatalf("submit task: %v", err)
	}

	// Simulate the interleaving where workerLoop has already passed its
	// pre-cancelled check, but executeTask has not registered its cancel func.
	if err := engine.Cancel(task.ID); err != nil {
		t.Fatalf("cancel pending task: %v", err)
	}

	engine.executeTask(task)

	if started {
		t.Fatal("handler started after the task had already been cancelled")
	}
}
