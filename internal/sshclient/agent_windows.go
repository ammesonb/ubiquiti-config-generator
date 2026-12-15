//go:build windows

package sshclient

import (
	"context"
	"net"
	"os"
	"strings"

	"github.com/Microsoft/go-winio"
)

// DefaultAgentSocket falls back to the Windows OpenSSH pipe when SSH_AUTH_SOCK is unset.
func DefaultAgentSocket() string {
	if socket := os.Getenv("SSH_AUTH_SOCK"); socket != "" {
		return socket
	}
	return `\\.\pipe\openssh-ssh-agent`
}

func dialAgent(ctx context.Context, path string) (net.Conn, error) {
	if strings.HasPrefix(path, `\\.\pipe\`) {
		return winio.DialPipeContext(ctx, path)
	}
	return (&net.Dialer{}).DialContext(ctx, "unix", path)
}
