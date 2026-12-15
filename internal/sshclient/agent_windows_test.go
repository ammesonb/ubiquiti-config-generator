//go:build windows

package sshclient

import (
	"crypto/rand"
	"net"
	"testing"

	"github.com/Microsoft/go-winio"
)

func testAgentListener(t *testing.T) (net.Listener, string) {
	t.Helper()
	path := `\\.\pipe\ubq-agent-test-` + rand.Text()
	listener, err := winio.ListenPipe(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	return listener, path
}
