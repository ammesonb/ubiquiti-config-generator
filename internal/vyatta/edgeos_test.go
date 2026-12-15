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

func TestNativeCommitUsesFirmwareCommand(t *testing.T) {
	transport := &edgeOSTransport{result: sshclient.Result{Stdout: []byte("42")}}
	s := newEdgeOSSession(transport)
	s.loaded = true
	if err := s.CommitConfirmed(context.Background(), time.Minute); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(transport.script, "commit-confirm 1") || strings.Contains(transport.script, "--action=commit-confirm") || strings.Contains(transport.script, "commit >/dev/null") {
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
func newEdgeOSSession(client transport) *session {
	s := newSession(client)
	s.commands = edgeOSCommands
	return s
}

func TestFailurePreventsConfirmationAndSave(t *testing.T) {
	for _, result := range []sshclient.Result{{}, {Stdout: []byte("garbage")}} {
		transport := &edgeOSTransport{result: result}
		s := newEdgeOSSession(transport)
		s.loaded = true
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
		Stdout: []byte("merge is unavailable\nsensitive warning\ncommit-confirm is unavailable\nUBQ_PREFLIGHT:failed\n"),
		Stderr: []byte("sensitive diagnostic"),
	}}
	err := prepareEdgeOS(context.Background(), newEdgeOSSession(transport))
	requireStage(t, err, deployment.StagePrepare)
	if transport.calls != 1 || !strings.Contains(err.Error(), "merge is unavailable\n") ||
		!strings.HasSuffix(err.Error(), "commit-confirm is unavailable") || strings.Contains(err.Error(), "sensitive") {
		t.Fatalf("unexpected preflight result after %d calls: %v", transport.calls, err)
	}
}

func TestUnknownPreflightFailureDoesNotExposeOutputOrAllowDeployment(t *testing.T) {
	transport := &edgeOSTransport{result: sshclient.Result{
		Stdout: []byte("merge is unavailable sensitive\nUBQ_PREFLIGHT:failed\n"),
	}}
	err := prepareEdgeOS(context.Background(), newEdgeOSSession(transport))
	requireStage(t, err, deployment.StagePrepare)
	if transport.calls != 1 || !strings.Contains(err.Error(), "could not be verified") || strings.Contains(err.Error(), "sensitive") {
		t.Fatalf("unexpected preflight failure: %v", err)
	}
}

func TestPreflightRejectsInvalidReports(t *testing.T) {
	for _, report := range []string{"", "merge is unavailable\n", "UBQ_PREFLIGHT:failed\nUBQ_PREFLIGHT:passed\n", "merge is unavailable\nUBQ_PREFLIGHT:passed\n"} {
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

func TestMergeFailureStopsCommit(t *testing.T) {
	transport := &edgeOSTransport{}
	s := newEdgeOSSession(transport)
	s.loaded = true
	s.files["management.boot"] = true
	transport.err = errors.New("merge failed")
	if err := s.MergeCandidate(context.Background(), "management.boot"); err == nil {
		t.Fatal("ignored merge failure")
	}
	calls := transport.calls
	if err := s.CommitConfirmed(context.Background(), time.Minute); err == nil {
		t.Fatal("ignored failed candidate")
	}
	if transport.calls != calls {
		t.Fatal("attempted commit after failed merge")
	}
}
