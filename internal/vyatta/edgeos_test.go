package vyatta

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ammesonb/ubiquiti-config-generator/internal/deployment"
	"github.com/ammesonb/ubiquiti-config-generator/internal/sshclient"
)

func TestCommitTimeoutCheckpoints(t *testing.T) {
	output := "private diagnostics\r\n"
	for _, tc := range []struct{ marker, want string }{
		{"", "no configuration session checkpoint"},
		{sessionReady, "checking for an existing rollback"},
		{rollbackClear, "waiting for commit-confirm"},
		{commitReturned, "checking for unapplied changes"},
		{candidateApplied, "checking that rollback is pending"},
		{rollbackVerified, "waiting for the SSH command"},
	} {
		output += tc.marker + "\r\nprivate diagnostic\r\n"
		client := &edgeOSTransport{result: sshclient.Result{Stdout: []byte(output)}, err: context.DeadlineExceeded}
		s := newEdgeOSSession(client)
		s.staged = true
		err := s.CommitConfirmed(t.Context(), time.Minute)
		requireStage(t, err, deployment.StageCommit)
		if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), tc.want) ||
			!strings.Contains(err.Error(), "context deadline exceeded") || strings.Contains(err.Error(), "private") {
			t.Fatalf("after %q: %v", tc.marker, err)
		}
		requireStage(t, s.Confirm(t.Context()), deployment.StageConfirm)
	}
}

type edgeOSTransport struct {
	script string
	input  []byte
	result sshclient.Result
	err    error
	calls  int
}

func (f *edgeOSTransport) Run(_ context.Context, command string, input []byte) (sshclient.Result, error) {
	f.calls++
	f.script = string(input)
	f.input = input
	return f.result, f.err
}
func (f *edgeOSTransport) Close() error { return nil }

func (f *edgeOSTransport) RunWithPTY(ctx context.Context, command string) (sshclient.Result, error) {
	return f.Run(ctx, command, []byte(command))
}

var successfulCommit = strings.Join(checkpoints, "\r\n") + "\r\nUBQ_ROLLBACK_JOB:42\r\n"

func TestNativeCommitUsesFirmwareCommand(t *testing.T) {
	transport := &edgeOSTransport{result: sshclient.Result{Stdout: []byte("Proceed? [yes]\r\n" + successfulCommit)}}
	s := newEdgeOSSession(transport)
	s.staged = true
	if err := s.CommitConfirmed(context.Background(), time.Minute); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(transport.script, "/bin/bash -c ") || !strings.Contains(transport.script, "commit-confirm 1") || strings.Contains(transport.script, "--action=commit-confirm") || strings.Contains(transport.script, "commit >/dev/null") {
		t.Fatal("bypassed native commit-confirm")
	}
	if s.rollbackJob != "42" {
		t.Fatal("lost confirmation identity")
	}
	transport.result.Stdout = []byte("43")
	if _, err := s.ConfirmationPending(context.Background()); err == nil {
		t.Fatal("accepted unrelated confirmation job")
	}
}

func TestCommitRejectsContradictoryReports(t *testing.T) {
	for _, tc := range []struct{ output, stderr, reason string }{
		{"Commit failed\r\n" + successfulCommit, "", "device reported a failed commit"},
		{successfulCommit, "Commit failed\n", "device reported a failed commit"},
		{"UBQ_COMMIT:unapplied\r\n", "", "changes remain unapplied"},
		{sessionReady + "\n" + successfulCommit, "", "unexpected commit checkpoint"},
		{"UBQ_COMMIT:unknown\n" + successfulCommit, "", "unrecognized commit checkpoint"},
		{strings.Replace(successfulCommit, commitReturned, "", 1), "", "unexpected commit checkpoint"},
		{"", "", "incomplete commit verification"},
		{strings.Replace(successfulCommit, "42", "0", 1), "", "invalid rollback job"},
		{successfulCommit + "UBQ_ROLLBACK_JOB:43\n", "", "invalid rollback job"},
	} {
		s := newEdgeOSSession(&edgeOSTransport{result: sshclient.Result{Stdout: []byte(tc.output), Stderr: []byte(tc.stderr)}})
		s.staged = true
		err := s.CommitConfirmed(t.Context(), time.Minute)
		if err == nil || !strings.Contains(err.Error(), tc.reason) {
			t.Fatalf("expected %q, got %v", tc.reason, err)
		}
		requireStage(t, s.Confirm(t.Context()), deployment.StageConfirm)
		requireStage(t, s.Save(t.Context()), deployment.StageSave)
	}
}
func newEdgeOSSession(client transport) *session {
	s := newSession(client)
	s.commands = edgeOSCommands
	return s
}

func TestFailurePreventsConfirmationAndSave(t *testing.T) {
	for _, result := range []sshclient.Result{{}, {Stdout: []byte("42")}, {Stdout: []byte("UBQ_ROLLBACK_JOB:abc\r\n")}, {Stdout: []byte("UBQ_ROLLBACK_JOB:42\r\nerror")}} {
		transport := &edgeOSTransport{result: result}
		s := newEdgeOSSession(transport)
		s.staged = true
		if err := s.CommitConfirmed(context.Background(), time.Minute); err == nil {
			t.Fatal("accepted missing recovery job")
		}
		before := transport.calls
		if err := s.Confirm(context.Background()); err == nil {
			t.Fatal("confirmed failed commit")
		}
		if err := s.Save(context.Background()); err == nil {
			t.Fatal("saved failed commit")
		}
		if transport.calls != before {
			t.Fatal("executed confirm or save after failed commit")
		}
	}
}

func TestPreflightCollectsFailuresBeforeReadingMetadata(t *testing.T) {
	transport := &edgeOSTransport{result: sshclient.Result{
		Stdout: []byte("load is unavailable\nsensitive warning\ncommit-confirm is unavailable\nUBQ_PREFLIGHT:failed\n"),
		Stderr: []byte("sensitive diagnostic"),
	}}
	err := prepareEdgeOS(context.Background(), newEdgeOSSession(transport))
	requireStage(t, err, deployment.StagePrepare)
	if transport.calls != 1 || !strings.Contains(err.Error(), "load is unavailable\n") ||
		!strings.HasSuffix(err.Error(), "commit-confirm is unavailable") || strings.Contains(err.Error(), "sensitive") {
		t.Fatalf("unexpected preflight result after %d calls: %v", transport.calls, err)
	}
}

func TestUnknownPreflightFailureDoesNotExposeOutputOrAllowDeployment(t *testing.T) {
	transport := &edgeOSTransport{result: sshclient.Result{
		Stdout: []byte("load is unavailable sensitive\nUBQ_PREFLIGHT:failed\n"),
	}}
	err := prepareEdgeOS(context.Background(), newEdgeOSSession(transport))
	requireStage(t, err, deployment.StagePrepare)
	if transport.calls != 1 || !strings.Contains(err.Error(), "could not be verified") || strings.Contains(err.Error(), "sensitive") {
		t.Fatalf("unexpected preflight failure: %v", err)
	}
}

func TestPreflightRejectsInvalidReports(t *testing.T) {
	for _, report := range []string{"", "load is unavailable\n", "UBQ_PREFLIGHT:failed\nUBQ_PREFLIGHT:passed\n", "load is unavailable\nUBQ_PREFLIGHT:passed\n"} {
		transport := &edgeOSTransport{result: sshclient.Result{Stdout: []byte(report)}}
		err := prepareEdgeOS(context.Background(), newEdgeOSSession(transport))
		requireStage(t, err, deployment.StagePrepare)
		if transport.calls != 1 || strings.Contains(err.Error(), "sensitive") {
			t.Fatalf("unexpected error for %q: %v", report, err)
		}
	}
}

func TestMissingMetadataReportsPreparationFailure(t *testing.T) {
	s := newEdgeOSSession(&edgeOSTransport{result: sshclient.Result{Stdout: []byte("sensitive device output")}})
	err := readEdgeOSMetadata(context.Background(), s)
	requireStage(t, err, deployment.StagePrepare)
	if !strings.Contains(err.Error(), "lacks firmware metadata") || strings.Contains(err.Error(), "sensitive") {
		t.Fatalf("unexpected preparation failure: %v", err)
	}
}

func TestUploadAddsMetadataWithoutChangingManagementSettings(t *testing.T) {
	transport := &edgeOSTransport{}
	s := newEdgeOSSession(transport)
	s.metadata = []byte(`/* === vyatta-config-version: "system@1" === */`)
	config := []byte("interfaces { ethernet eth0 { address 10.16.32.111/24 } }\n")
	if _, err := s.Upload(context.Background(), deployment.Artifact{Content: config}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(transport.input), string(config)) || !strings.Contains(string(transport.input), "vyatta-config-version:") {
		t.Fatal("did not preserve body and append firmware metadata")
	}
}
