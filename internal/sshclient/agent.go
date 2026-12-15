package sshclient

import (
	"bytes"
	"context"
	"errors"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

func agentAuthentication(ctx context.Context, socket string, publicKey []byte) (ssh.AuthMethod, func(), error) {
	connection, err := dialAgent(ctx, socket)
	if err != nil {
		return nil, nil, errors.New("cannot connect to SSH agent; start the agent and make the SSH identity available")
	}
	if deadline, ok := ctx.Deadline(); ok {
		if err := connection.SetDeadline(deadline); err != nil {
			_ = connection.Close()
			return nil, nil, err
		}
	}
	stop := context.AfterFunc(ctx, func() { _ = connection.Close() })
	closeAgent := func() { stop(); _ = connection.Close() }
	client := agent.NewClient(connection)
	return ssh.PublicKeysCallback(func() ([]ssh.Signer, error) {
		signers, err := client.Signers()
		if err != nil {
			return nil, errors.New("cannot list SSH agent identities")
		}
		if len(publicKey) == 0 {
			if len(signers) == 0 {
				return nil, errors.New("SSH agent has no identities")
			}
			return signers, nil
		}
		for _, signer := range signers {
			if bytes.Equal(signer.PublicKey().Marshal(), publicKey) {
				return []ssh.Signer{signer}, nil
			}
		}
		return nil, errors.New("selected public key is not available in the SSH agent")
	}), closeAgent, nil
}
