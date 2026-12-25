//go:build windows

package ssh

import (
	"fmt"
	"net"
	"os"

	"golang.org/x/crypto/ssh/agent"
)

// dialSSHAgent connects to SSH_AUTH_SOCK on Windows when a compatible Unix socket is configured.
// OpenSSH's default named-pipe agent requires winio; when unavailable we return a clear error.
func dialSSHAgent() (agent.ExtendedAgent, net.Conn, error) {
	sock := os.Getenv("SSH_AUTH_SOCK")
	if sock == "" {
		return nil, nil, fmt.Errorf("SSH_AUTH_SOCK is not set (configure an OpenSSH Unix socket or use key authentication)")
	}
	conn, err := net.Dial("unix", sock)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to connect to SSH agent (%s): %w", sock, err)
	}
	return agent.NewClient(conn), conn, nil
}
