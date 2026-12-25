//go:build !windows

package ssh

import (
	"fmt"
	"net"
	"os"

	"golang.org/x/crypto/ssh/agent"
)

// dialSSHAgent connects to the system SSH agent using SSH_AUTH_SOCK.
func dialSSHAgent() (agent.ExtendedAgent, net.Conn, error) {
	sock := os.Getenv("SSH_AUTH_SOCK")
	if sock == "" {
		return nil, nil, fmt.Errorf("SSH_AUTH_SOCK is not set")
	}
	conn, err := net.Dial("unix", sock)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to connect to SSH agent (%s): %w", sock, err)
	}
	return agent.NewClient(conn), conn, nil
}
