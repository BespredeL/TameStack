package docker

import (
	"fmt"
	"strings"

	"tamestack/internal/ssh"
)

func buildContainerLogsCommand(containerID string, lines int) (string, error) {
	if err := ssh.ValidateToken(containerID, "container id"); err != nil {
		return "", err
	}
	if lines <= 0 {
		lines = 200
	}
	return fmt.Sprintf("docker logs --tail %d %s 2>&1", lines, ssh.ShellEscape(containerID)), nil
}

func buildReadComposeFileCommand(workingDir string) (string, error) {
	if err := ssh.ValidateRemotePath(workingDir, false); err != nil {
		return "", err
	}
	dir := strings.TrimRight(workingDir, "/")
	composeYAML := ssh.ShellEscape(dir + "/compose.yaml")
	dockerComposeYAML := ssh.ShellEscape(dir + "/docker-compose.yml")
	return fmt.Sprintf("cat %s 2>/dev/null || cat %s 2>/dev/null", composeYAML, dockerComposeYAML), nil
}
