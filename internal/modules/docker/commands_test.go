package docker

import (
	"strings"
	"testing"
)

func TestBuildContainerLogsCommandValidatesAndEscapesContainerID(t *testing.T) {
	if _, err := buildContainerLogsCommand("container;id", 100); err == nil {
		t.Fatal("expected unsafe container id to be rejected")
	}

	cmd, err := buildContainerLogsCommand("web-api_1", 50)
	if err != nil {
		t.Fatalf("build command: %v", err)
	}
	if want := "docker logs --tail 50 'web-api_1' 2>&1"; cmd != want {
		t.Fatalf("command = %q, want %q", cmd, want)
	}
}

func TestBuildReadComposeFileCommandValidatesAndEscapesWorkingDir(t *testing.T) {
	if _, err := buildReadComposeFileCommand("relative/path"); err == nil {
		t.Fatal("expected relative path to be rejected")
	}
	if _, err := buildReadComposeFileCommand("/opt/stacks/../etc"); err == nil {
		t.Fatal("expected parent traversal to be rejected")
	}

	cmd, err := buildReadComposeFileCommand("/opt/stacks/my app")
	if err != nil {
		t.Fatalf("build command: %v", err)
	}
	if !strings.Contains(cmd, "cat '/opt/stacks/my app/compose.yaml'") ||
		!strings.Contains(cmd, "cat '/opt/stacks/my app/docker-compose.yml'") {
		t.Fatalf("working directory is not safely quoted: %s", cmd)
	}
}
