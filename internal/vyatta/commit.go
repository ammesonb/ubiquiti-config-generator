package vyatta

import (
	"bytes"
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ammesonb/ubiquiti-config-generator/internal/deployment"
	"github.com/ammesonb/ubiquiti-config-generator/internal/sshclient"
)

const (
	sessionReady     = "UBQ_COMMIT:session_ready"
	rollbackClear    = "UBQ_COMMIT:rollback_clear"
	commitReturned   = "UBQ_COMMIT:command_returned"
	candidateApplied = "UBQ_COMMIT:candidate_applied"
	rollbackVerified = "UBQ_COMMIT:rollback_verified"
)

func (s *session) commitScript(timeout time.Duration) string {
	checkpoint := func(marker string) string {
		return shellCommand(`printf '\n%s\n'`, marker)
	}
	script := s.withConfigurationSession(
		checkpoint(sessionReady),
		s.commands.requireNoPendingRollback,
		checkpoint(rollbackClear),
		s.commands.commit(timeout),
		checkpoint(commitReturned),
		verifyCandidateApplied,
		checkpoint(candidateApplied),
		s.commands.requirePendingRollback,
		checkpoint(rollbackVerified),
	)
	if s.commands.jobIdentity {
		script = shellScript(script, `printf 'UBQ_ROLLBACK_JOB:%s\n' "$job"`)
	}
	return script
}

var validJobID = regexp.MustCompile(`^[1-9][0-9]*$`)
var commitFailed = regexp.MustCompile(`(?m)^[ \t]*Commit failed[ \t]*\r?$`)
var checkpoints = []string{sessionReady, rollbackClear, commitReturned, candidateApplied, rollbackVerified}

// EdgeOS can print a commit failure and still exit successfully. Require the
// complete sequence of checks before allowing confirmation.
func checkCommit(result sshclient.Result, err error, requireJob bool) (string, deployment.FailureReason) {
	next := 0
	job := ""
	for raw := range bytes.Lines(result.Stdout) {
		line := string(bytes.TrimRight(raw, "\r\n"))
		if line == "UBQ_COMMIT:unapplied" {
			return "", "configuration changes remain unapplied"
		}
		if index := slices.Index(checkpoints, line); index >= 0 {
			if index != next {
				return "", "unexpected commit checkpoint sequence"
			}
			next++
		} else if strings.HasPrefix(line, "UBQ_COMMIT:") {
			return "", "unrecognized commit checkpoint"
		}
		if id, ok := strings.CutPrefix(line, "UBQ_ROLLBACK_JOB:"); ok {
			if !requireJob || next != len(checkpoints) || job != "" || !validJobID.MatchString(id) {
				return "", "invalid rollback job report"
			}
			job = id
		} else if job != "" && line != "" {
			return "", "unexpected output after rollback job report"
		}
	}
	if commitFailed.Match(result.Stdout) || commitFailed.Match(result.Stderr) {
		return "", "device reported a failed commit"
	}
	if err == nil {
		if next != len(checkpoints) {
			return "", "incomplete commit verification"
		}
		if requireJob && job == "" {
			return "", "missing rollback job ID"
		}
		return job, ""
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return "", []deployment.FailureReason{
			"no configuration session checkpoint received",
			"session ready, checking for an existing rollback",
			"rollback check passed, waiting for commit-confirm to return successfully",
			"commit-confirm returned, checking for unapplied changes",
			"no unapplied changes, checking that rollback is pending",
			"rollback verified, waiting for the SSH command to finish",
		}[next]
	}
	return "", []deployment.FailureReason{
		"could not establish the configuration session",
		"could not rule out an existing rollback",
		"commit-confirm did not complete successfully",
		"could not verify whether all changes were applied",
		"could not verify pending rollback",
		"command failed after rollback verification",
	}[next]
}
