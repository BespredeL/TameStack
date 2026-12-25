package site

import (
	"strings"
	"testing"
)

func TestBuildDocumentRootPermissionsCommandPreservesExistingTree(t *testing.T) {
	cmd := buildDocumentRootPermissionsCommand("/var/www/example.test")
	if strings.Contains(cmd, "chown -R") || strings.Contains(cmd, "chmod -R") {
		t.Fatalf("command must not recursively change an existing tree: %s", cmd)
	}
	for _, want := range []string{
		"if [ -z \"$(ls -A",
		"chown www-data:www-data",
		"chown apache:apache",
		"chown nginx:nginx",
		"chmod 755",
	} {
		if !strings.Contains(cmd, want) {
			t.Errorf("command missing %q: %s", want, cmd)
		}
	}
	if strings.Contains(cmd, "/var/www/example.test;") {
		t.Fatalf("path must remain shell-escaped: %s", cmd)
	}
}

func TestBuildDocumentRootPermissionsCommandEscapesPath(t *testing.T) {
	cmd := buildDocumentRootPermissionsCommand("/var/www/example test")
	if !strings.Contains(cmd, "'/var/www/example test'") {
		t.Fatalf("expected shell-escaped document root: %s", cmd)
	}
}
