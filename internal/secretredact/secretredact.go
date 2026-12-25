// Package secretredact centralizes secret masking for persisted task payloads
// and log text. JSON payloads are scrubbed structurally so their syntax and
// unrelated embedded configuration strings are preserved.
package secretredact

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

var privateKeyRegex = regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----`)

var passwordRegex = regexp.MustCompile(`(?i)("?(?:password|secret|passphrase|token|api_key|sudo_secret)"?\s*[:=]\s*"?)([^"\s,}]+)`)

var (
	secretKeyRegex  = regexp.MustCompile(`(?i)(password|secret|passphrase|token|api_key|sudo_secret)\s*[:=]\s*["']?([^"' \n\r,]+)["']?`)
	authHeaderRegex = regexp.MustCompile(`(?i)(Bearer|Basic)\s+[A-Za-z0-9_\-\.~+/=]+`)
)

var sensitiveJSONKeys = map[string]struct{}{
	"password": {}, "secret": {}, "passphrase": {}, "token": {},
	"api_key": {}, "sudo_secret": {}, "database_password": {},
	"root_pass": {}, "private_key": {}, "client_secret": {},
}

func isSensitiveKey(key string) bool {
	key = strings.ToLower(key)
	if _, ok := sensitiveJSONKeys[key]; ok {
		return true
	}
	return strings.HasSuffix(key, "_password") || strings.HasSuffix(key, "_secret") ||
		strings.HasSuffix(key, "_token") || strings.HasSuffix(key, "_api_key")
}

func redactJSONValue(value any) any {
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			if isSensitiveKey(key) {
				if child != nil {
					v[key] = "[REDACTED_SECRET]"
				}
				continue
			}
			v[key] = redactJSONValue(child)
		}
		return v
	case []any:
		for i, child := range v {
			v[i] = redactJSONValue(child)
		}
		return v
	default:
		return v
	}
}

// ScrubSecrets masks secret fields in JSON structurally. Non-JSON text retains
// the legacy textual redaction behavior for logs and AI context.
func ScrubSecrets(input string) string {
	if input == "" {
		return ""
	}
	if json.Valid([]byte(input)) {
		decoder := json.NewDecoder(bytes.NewBufferString(input))
		decoder.UseNumber()
		var value any
		if err := decoder.Decode(&value); err == nil {
			value = redactJSONValue(value)
			encoded, err := json.Marshal(value)
			if err == nil {
				return string(encoded)
			}
		}
	}
	out := privateKeyRegex.ReplaceAllString(input, "[REDACTED_PRIVATE_KEY]")
	return passwordRegex.ReplaceAllString(out, "$1[REDACTED_SECRET]")
}

// ScrubLogText masks secrets and auth headers while preserving their labels.
func ScrubLogText(input string) string {
	if input == "" {
		return ""
	}
	out := privateKeyRegex.ReplaceAllString(input, "[REDACTED_PRIVATE_KEY]")
	out = authHeaderRegex.ReplaceAllString(out, "$1 [REDACTED_TOKEN]")
	out = secretKeyRegex.ReplaceAllStringFunc(out, func(m string) string {
		parts := strings.SplitN(m, ":", 2)
		sep := ":"
		if len(parts) < 2 {
			parts = strings.SplitN(m, "=", 2)
			sep = "="
		}
		if len(parts) == 2 {
			return fmt.Sprintf("%s%s\"[REDACTED_SECRET]\"", parts[0], sep)
		}
		return m
	})
	return out
}
