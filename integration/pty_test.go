//go:build integration

package integration

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ammesonb/ubiquiti-config-generator/internal/sshclient"
	"github.com/ammesonb/ubiquiti-config-generator/internal/testlab"
	"golang.org/x/crypto/ssh"
)

func TestPTYCompletion(t *testing.T) {
	requireTestTags(t, "deploy")
	if !*dockerLab {
		t.Skip("disposable lab only")
	}
	t.Parallel()
	cfg := provisionDockerLab(t).config
	ctx := t.Context()
	if err := testlab.Smoke(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	client, err := sshclient.Dial(ctx, sshclient.Config{
		Address: cfg.Address, User: cfg.User, Auth: []ssh.AuthMethod{cfg.Auth},
		HostKey: cfg.HostKey, HostKeyAlgorithms: cfg.HostKeyAlgorithms,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()

	// Ignore hangup so the child can outlive its shell. Only the inherited
	// terminal descriptors differ between the two background cases.
	for _, tc := range []struct {
		name, script, lastOutput string
		timeout                  bool
	}{
		{"prompt_only", "", "FINISHED", false},
		{"inherited_terminal", `trap "" HUP; sleep 8 & child=$!
test -t 2 && kill -0 "$child" || exit 1
echo CHILD=$child`, "FINISHED", false},
		{"detached_streams", `trap "" HUP; sleep 8 </dev/null >/dev/null 2>&1 &`, "FINISHED", false},
		{"second_prompt", `echo WAITING; read -t 8 answer </dev/tty || exit 1`, "WAITING", true},
		{"shell_still_running", "echo WORKING; sleep 8", "WORKING", true},
		{"after_timeout", "", "FINISHED", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			cmd := `/bin/bash -c '
probe() { echo Proceed >/dev/tty && read -r answer && test "$answer" = y; }
probe <<< y >/dev/null || exit 1
` + tc.script + `
echo FINISHED
exit 0'`
			start := time.Now()
			result, err := client.RunWithPTY(ctx, cmd)
			t.Logf("elapsed %s, output %q, error %v", time.Since(start), result.Stdout, err)
			if !bytes.Contains(result.Stdout, []byte(tc.lastOutput)) {
				t.Fatalf("expected %s before the command returned", tc.lastOutput)
			}
			if tc.name == "inherited_terminal" {
				_, tail, ok := bytes.Cut(result.Stdout, []byte("CHILD="))
				pid, _, _ := bytes.Cut(tail, []byte("\r"))
				if !ok || len(pid) == 0 || len(bytes.Trim(pid, "0123456789")) != 0 {
					t.Fatal("expected child pid")
				}
				r, check := client.Run(ctx, "ps -o pid,stat,comm -p "+string(pid), nil)
				t.Logf("after SSH returned: %s", r.Stdout)
				if check != nil || !bytes.Contains(r.Stdout, []byte("sleep")) {
					t.Fatal("background process did not survive")
				}
			}
			if tc.timeout && !errors.Is(err, context.DeadlineExceeded) || !tc.timeout && err != nil {
				t.Fatalf("unexpected terminal completion: %v", err)
			}
		})
	}
}
