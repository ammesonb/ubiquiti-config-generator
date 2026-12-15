//go:build !windows

package sshclient

import (
	"context"
	"net"
	"os"
)

// DefaultAgentSocket returns an empty path when SSH_AUTH_SOCK is unset.
func DefaultAgentSocket() string {
	return os.Getenv("SSH_AUTH_SOCK")
}

func dialAgent(ctx context.Context, path string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "unix", path)
}
