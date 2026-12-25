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

func TestAddDomainScriptUsesExactChecksAndEscaping(t *testing.T) {
	script := buildAddDomainScript("my.example.com")
	for _, want := range []string{
		"set -eu",
		"grep -qxF -- 'my.example.com' /etc/postfix/virtual_domains",
		"awk -v target='mail._domainkey.my.example.com'",
		"awk -v target='*@my.example.com'",
		"mkdir -p -- '/etc/opendkim/keys/my.example.com'",
		"chown -R opendkim:opendkim -- '/etc/opendkim/keys/my.example.com'",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("add domain script missing %q:\n%s", want, script)
		}
	}
	if strings.Contains(script, `grep -q "mail._domainkey.`) || strings.Contains(script, `grep -q "*@`) {
		t.Fatalf("add domain script must not use regex grep:\n%s", script)
	}
}

func TestCreateMailboxAndSaveAliasUseExactKeys(t *testing.T) {
	createScript := buildCreateMailboxScript("a.b@example.com", "example.com", "a.b", "{SHA512-CRYPT}$6$salt$hash")
	for _, want := range []string{
		"set -eu",
		"awk -v target='a.b@example.com' 'index($0, target \":\") != 1'",
		"awk -v target='a.b@example.com' '$1 != target'",
		"mkdir -p -- '/var/mail/vhosts/example.com/a.b'",
		"chown -R vmail:vmail -- '/var/mail/vhosts/example.com'",
	} {
		if !strings.Contains(createScript, want) {
			t.Errorf("create mailbox script missing %q:\n%s", want, createScript)
		}
	}
	if strings.Contains(createScript, "grep -v") {
		t.Fatalf("create mailbox script must not use regex grep -v:\n%s", createScript)
	}

	aliasScript := buildSaveAliasScript("a.b@example.com", "dest@example.com")
	for _, want := range []string{
		"set -eu",
		"awk -v target='a.b@example.com' '$1 != target'",
		"postmap /etc/postfix/virtual_aliases",
		"systemctl reload postfix",
	} {
		if !strings.Contains(aliasScript, want) {
			t.Errorf("save alias script missing %q:\n%s", want, aliasScript)
		}
	}
	if strings.Contains(aliasScript, "grep -v") {
		t.Fatalf("save alias script must not use regex grep -v:\n%s", aliasScript)
	}
}
