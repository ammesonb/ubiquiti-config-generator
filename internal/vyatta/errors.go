package vyatta

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/ammesonb/ubiquiti-config-generator/internal/sshclient"
)

// CommandError retains device diagnostics separately from the printable failure.
type CommandError struct {
	Result sshclient.Result
	Err    error
}

func (e *CommandError) Error() string { return "device command failed" }
func (e *CommandError) Unwrap() error { return e.Err }

var bindWarning = regexp.MustCompile(`^/etc/bash_completion\.d/vyatta-cfg: line [0-9]+: bind: warning: line editing not enabled$`)

// Diagnostics preserves device formatting while escaping terminal controls.
// The text can still contain credentials and configuration.
func (e *CommandError) Diagnostics() string {
	var lines []string
	for _, stream := range [][]byte{e.Result.Stdout, e.Result.Stderr} {
		for raw := range strings.Lines(string(stream)) {
			line := strings.TrimSuffix(strings.TrimSuffix(raw, "\n"), "\r")
			if bindWarning.MatchString(line) || slices.Contains(checkpoints, line) || line == "UBQ_COMMIT:unapplied" {
				continue
			}
			if id, ok := strings.CutPrefix(line, "UBQ_ROLLBACK_JOB:"); ok && validJobID.MatchString(id) {
				continue
			}
			if strings.TrimSpace(line) == "" {
				if len(lines) != 0 && lines[len(lines)-1] != "" {
					lines = append(lines, "")
				}
				continue
			}
			var safe strings.Builder
			for _, r := range line {
				if unicode.IsPrint(r) || r == '\t' {
					safe.WriteRune(r)
				} else {
					quoted := strconv.QuoteRune(r)
					safe.WriteString(quoted[1 : len(quoted)-1])
				}
			}
			lines = append(lines, safe.String())
		}
	}
	return strings.TrimSuffix(strings.Join(lines, "\n"), "\n")
}
