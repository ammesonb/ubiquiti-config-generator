//go:build integration

package integration

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ammesonb/ubiquiti-config-generator/internal/cli"
	"github.com/ammesonb/ubiquiti-config-generator/internal/deployment"
	"github.com/ammesonb/ubiquiti-config-generator/internal/sshclient"
	"github.com/ammesonb/ubiquiti-config-generator/internal/testlab"
	"github.com/ammesonb/ubiquiti-config-generator/internal/vyos"
	"golang.org/x/crypto/ssh"
)

func TestGeneratedFilesLoadAndMerge(t *testing.T) {
	requireTestTags(t, "deploy")
	if !*dockerLab {
		t.Skip("disposable lab only")
	}
	lab := provisionDockerLab(t)
	cfg := lab.config
	ctx := context.Background()
	if err := testlab.Smoke(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	s, err := (vyos.Dialer{SSH: sshclient.Config{Address: cfg.Address, User: cfg.User, Auth: []ssh.AuthMethod{cfg.Auth}, HostKey: cfg.HostKey, HostKeyAlgorithms: cfg.HostKeyAlgorithms, CommandTimeout: time.Minute}}).Dial(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close(ctx) }()
	base, err := s.ReadActiveConfiguration(ctx)
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	management := filepath.Join(directory, "management.boot")
	if err := os.WriteFile(management, base, 0o600); err != nil {
		t.Fatal(err)
	}
	generated := filepath.Join(directory, "generated")
	var output bytes.Buffer
	if code := cli.Run(ctx, []string{"--generate-test-files", "--merge-file", management, "--output-dir", generated}, cli.Streams{Output: &output, Error: &output}); code != 0 {
		t.Fatal(output.String())
	}
	testConfig, err := os.ReadFile(filepath.Join(generated, "test-a.boot"))
	if err != nil {
		t.Fatal(err)
	}
	file, err := s.Upload(ctx, deployment.Artifact{Content: testConfig})
	if err != nil {
		t.Fatal(err)
	}

	mergeFile, err := s.Upload(ctx, deployment.Artifact{Content: base})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.LoadCandidate(ctx, file); err != nil {
		var command *vyos.CommandError
		if errors.As(err, &command) {
			t.Fatalf("synthetic fixture load: %s %s", command.Result.Stdout, command.Result.Stderr)
		}
		t.Fatal(err)
	}
	if err := s.MergeCandidate(ctx, mergeFile); err != nil {
		var command *vyos.CommandError
		if errors.As(err, &command) {
			t.Fatalf("synthetic fixture merge: %s %s", command.Result.Stdout, command.Result.Stderr)
		}
		t.Fatal(err)
	}

}
