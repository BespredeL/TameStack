package mail

import (
	"context"
	"strings"
	"testing"
)

func TestMailValidation(t *testing.T) {
	if err := ValidateEmail("admin@example.com"); err != nil {
		t.Errorf("unexpected error for valid email: %v", err)
	}
	for _, bad := range []string{"", "not-an-email", "a@b;id.com", "a@b\n.com"} {
		if err := ValidateEmail(bad); err == nil {
			t.Errorf("ValidateEmail(%q) expected error, got nil", bad)
		}
	}

	svc := &Service{}
	if _, err := svc.CreateMailbox(context.Background(), "srv-1", "info@example.com", "short", 0); err == nil {
		t.Errorf("expected error for short mailbox password")
	}
}

func TestDeleteMailboxScriptUsesExactKeys(t *testing.T) {
	script := buildDeleteMailboxScript("a.b@example.com")
	for _, want := range []string{
		"awk -v target=",
		"index($0, target \":\") != 1",
		"$1 != target",
		"postmap /etc/postfix/virtual_mailboxes",
		"systemctl reload postfix",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("mailbox delete script missing %q: %s", want, script)
		}
	}
	if strings.Contains(script, "grep -v") {
		t.Fatal("mailbox deletion must not interpolate email into a regular expression")
	}
}

func TestDeleteAliasScriptUsesExactKeys(t *testing.T) {
	script := buildDeleteAliasScript("a.b@example.com")
	for _, want := range []string{
		"awk -v target=",
		"$1 != target",
		"postmap /etc/postfix/virtual_aliases",
		"systemctl reload postfix",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("alias delete script missing %q: %s", want, script)
		}
	}
	if strings.Contains(script, "grep -v") {
		t.Fatal("alias deletion must not interpolate email into a regular expression")
	}
}

func TestDeleteMailScriptsEscapeShellArguments(t *testing.T) {
	for name, script := range map[string]string{
		"mailbox": buildDeleteMailboxScript("x'; touch /tmp/pwned; #@example.com"),
		"alias":   buildDeleteAliasScript("x'; touch /tmp/pwned; #@example.com"),
	} {
		if strings.Contains(script, "target=x'; touch") {
			t.Errorf("%s script contains unescaped shell input: %s", name, script)
		}
	}
}
