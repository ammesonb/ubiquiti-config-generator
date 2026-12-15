package sshclient

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

func TestAgentAuthenticationAndKeySelection(t *testing.T) {
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	keyring := agent.NewKeyring()
	if err := keyring.Add(agent.AddedKey{PrivateKey: private}); err != nil {
		t.Fatal(err)
	}
	for _, selected := range []bool{true, false} {
		t.Run(map[bool]string{true: "selected_key", false: "missing_key"}[selected], func(t *testing.T) {
			agentListener, socket := testAgentListener(t)
			agentDone := make(chan struct{})
			go func() {
				defer close(agentDone)
				connection, err := agentListener.Accept()
				if err != nil {
					return
				}
				defer func() { _ = connection.Close() }()
				_ = agent.ServeAgent(keyring, connection)
			}()
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = listener.Close() }()
			config := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
				if !bytes.Equal(key.Marshal(), signer.PublicKey().Marshal()) {
					return nil, errors.New("wrong key")
				}
				return nil, nil
			}}
			config.AddHostKey(signer)
			serverDone := make(chan struct{})
			go func() {
				defer close(serverDone)
				raw, err := listener.Accept()
				if err != nil {
					return
				}
				defer func() { _ = raw.Close() }()
				connection, channels, requests, err := ssh.NewServerConn(raw, config)
				if err != nil {
					return
				}
				defer func() { _ = connection.Close() }()
				go ssh.DiscardRequests(requests)
				for channel := range channels {
					_ = channel.Reject(ssh.Prohibited, "no commands in authentication test")
				}
			}()
			key := signer.PublicKey().Marshal()
			if !selected {
				key = []byte("unavailable identity")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			client, err := Dial(ctx, Config{Address: listener.Addr().String(), User: "test", HostKey: ssh.FixedHostKey(signer.PublicKey()), AgentSocket: socket, AgentPublicKey: key})
			if selected && err != nil {
				t.Fatal(err)
			}
			if !selected && err == nil {
				t.Fatal("authenticated using an unselected key")
			}
			if client != nil {
				_ = client.Close()
			}
			select {
			case <-agentDone:
			case <-ctx.Done():
				t.Fatal("agent connection leaked")
			}
			select {
			case <-serverDone:
			case <-ctx.Done():
				t.Fatal("SSH connection leaked")
			}
		})
	}
}
