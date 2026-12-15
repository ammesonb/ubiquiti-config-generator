package vyatta

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/ammesonb/ubiquiti-config-generator/internal/deployment"
)

type preflightCheck struct {
	command string
	message deployment.FailureReason
}

func preflightScript(checks []preflightCheck) string {
	var script strings.Builder
	script.WriteString("ubq_preflight=passed\n")
	for _, check := range checks {
		fmt.Fprintf(&script, "( %s ) >/dev/null 2>&1 || { ubq_preflight=failed; printf '%%s\\n' %s; }\n", check.command, quoteShellArgument(string(check.message)))
	}
	script.WriteString("printf 'UBQ_PREFLIGHT:%s\\n' \"$ubq_preflight\"\n")
	return script.String()
}

func (s *session) checkPrerequisites(ctx context.Context, checks []preflightCheck) error {
	result, err := s.run(ctx, deployment.StagePrepare, s.withConfigurationSession(preflightScript(checks)))
	if err != nil {
		return err
	}
	// Device output can include unrelated diagnostics. Only report messages defined by these checks.
	known := make(map[string]deployment.FailureReason, len(checks))
	for _, check := range checks {
		known[string(check.message)] = check.message
	}
	var failures []error
	var status string
	for line := range strings.Lines(string(result.Stdout)) {
		line = strings.TrimRight(line, "\r\n")
		switch line {
		case "UBQ_PREFLIGHT:passed", "UBQ_PREFLIGHT:failed":
			if status != "" && status != line {
				return stageError(deployment.StagePrepare, deployment.FailureReason("conflicting preflight results"))
			}
			status = line
		default:
			if reason, ok := known[line]; ok {
				failures = append(failures, stageError(deployment.StagePrepare, reason))
				delete(known, line)
			}
		}
	}
	if status != "UBQ_PREFLIGHT:passed" && len(failures) == 0 {
		return stageError(deployment.StagePrepare, deployment.FailureReason("device prerequisites could not be verified"))
	}
	return errors.Join(failures...)
}
