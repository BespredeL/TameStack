package secretredact

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestScrubSecretsPreservesJSONPayload(t *testing.T) {
	input := `{
		"password": "db secret with spaces",
		"database_password": "another secret",
		"api_key": "api-token-value",
		"proposed_content": "APP_KEY=base64:value\n# keep password = literal-config-value unchanged"
	}`

	got := ScrubSecrets(input)
	if !json.Valid([]byte(got)) {
		t.Fatalf("ScrubSecrets returned invalid JSON: %s", got)
	}

	var payload map[string]any
	if err := json.Unmarshal([]byte(got), &payload); err != nil {
		t.Fatalf("unmarshal scrubbed payload: %v", err)
	}

	for _, secret := range []string{
		"db secret with spaces",
		"another secret",
		"api-token-value",
	} {
		if strings.Contains(got, secret) {
			t.Errorf("scrubbed payload still contains secret %q: %s", secret, got)
		}
	}

	const wantContent = "APP_KEY=base64:value\n# keep password = literal-config-value unchanged"
	if payload["proposed_content"] != wantContent {
		t.Errorf("proposed_content was modified: got %q, want %q", payload["proposed_content"], wantContent)
	}
}
