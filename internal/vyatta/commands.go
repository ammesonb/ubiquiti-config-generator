package vyatta

import (
	"bytes"
	"context"
	_ "embed"
	"regexp"
	"strconv"
	"time"

	"github.com/ammesonb/ubiquiti-config-generator/internal/deployment"
)

type Firmware string

const (
	VyOS   Firmware = "vyos"
	EdgeOS Firmware = "edgeos"
)

type firmwareCommands struct {
	startup                  string
	loadCommandDefinitions   string
	preflight                func(context.Context, *session) error
	prepareUpload            func(content, metadata []byte) []byte
	requireNoPendingRollback string
	commit                   func(time.Duration) string
	commitRequiresPTY        bool
	requirePendingRollback   string
	pending                  string
	confirm                  func(string) string
	save                     func(string) string
	jobIdentity              bool
}

//go:embed configuration_session.vbash
var configurationSessionScript string

//go:embed edgeos_session.vbash
var edgeOSSessionScript string

func commandsFor(firmware Firmware) (firmwareCommands, error) {
	switch firmware {
	case "", VyOS:
		return vyOSCommands, nil
	case EdgeOS:
		return edgeOSCommands, nil
	default:
		return firmwareCommands{}, deployment.FailureReason("unsupported device firmware")
	}
}

func commitConfirm(timeout time.Duration) string {
	return "commit-confirm " + strconv.FormatInt(int64(timeout/time.Minute), 10)
}

// A failed commit can return success while leaving unapplied changes in the session.
const verifyCandidateApplied = `cli-shell-api sessionChanged
case $? in
    0) printf '\nUBQ_COMMIT:unapplied\n'; builtin exit 1 ;;
    1) ;;
    *) builtin exit 1 ;;
esac`

const vyOSReadRollbackState = "state=$(systemctl is-active commit-confirm.timer)"

func requireVyOSRollbackState(expected string) string {
	return shellScript(
		vyOSReadRollbackState,
		requireSuccess(`[ "$state" = `+quoteShellArgument(expected)+` ]`),
	)
}

var vyOSCommands = firmwareCommands{
	loadCommandDefinitions:   requireSuccess("source /opt/vyatta/etc/functions/script-template"),
	startup:                  configurationSessionScript,
	requireNoPendingRollback: requireVyOSRollbackState("inactive"),
	commit: func(timeout time.Duration) string {
		return requireSuccess(commitConfirm(timeout) + " no-prompt")
	},
	requirePendingRollback: requireVyOSRollbackState("active"),
	pending: shellScript(vyOSReadRollbackState, `case "$state" in
active) printf 'pending';;
inactive) printf 'clear';;
*) builtin exit 1;;
esac`),
	confirm: func(string) string {
		return shellScript(requireVyOSRollbackState("active"), requireSuccess("confirm"))
	},
	save: func(path string) string {
		return shellCommand("sudo sg vyattacfg -c", shellCommand("umask 077; /usr/libexec/vyos/vyos-save-config.py", path))
	},
}

// Read the native job's state without scheduling or canceling recovery ourselves.
const edgeOSPending = `job=''
if [ -e /var/run/confirm.job ]; then
    job=$(sudo -n cat /var/run/confirm.job) || builtin exit 1
    case "$job" in ''|*[!0-9]*) builtin exit 1;; esac
    jobs=$(sudo -n atq) || builtin exit 1
    if ! printf '%s\n' "$jobs" | awk '{print $1}' | grep -Fxq "$job"; then job=''; fi
fi`

var edgeOSCommands = firmwareCommands{
	// EdgeOS exposes the configuration functions only when entering configuration mode.
	loadCommandDefinitions: shellScript(
		"_OFR_CONFIGURE=ok",
		requireSuccess("source /etc/bash_completion.d/vyatta-cfg"),
	),
	startup:                  edgeOSSessionScript,
	preflight:                prepareEdgeOS,
	prepareUpload:            addEdgeOSMetadata,
	requireNoPendingRollback: requireSuccess("[ ! -e /var/run/confirm.job ]"),
	// EdgeOS writes its confirmation prompt to /dev/tty even with a redirected answer.
	commitRequiresPTY: true,
	commit: func(timeout time.Duration) string {
		return requireSuccess(commitConfirm(timeout) + " <<< 'y'")
	},
	requirePendingRollback: shellScript(edgeOSPending, requireSuccess(`[ -n "$job" ]`)),
	pending:                shellScript(edgeOSPending, `printf '%s' "$job"`),
	confirm: func(job string) string {
		return shellScript(
			edgeOSPending,
			requireSuccess(`[ "$job" = `+quoteShellArgument(job)+" ]"),
			requireSuccess(discardStdout("confirm")),
		)
	},
	// The shell save wrapper can mask the save program's exit status.
	save: func(path string) string {
		return shellCommand("sudo -n sg vyattacfg -c", shellCommand("umask 077; /opt/vyatta/sbin/vyatta-save-config.pl", path))
	},
	jobIdentity: true,
}

var edgeOSMetadataLine = regexp.MustCompile(`(?m)^/\*[^\r\n]*(?:Warning:|vyatta-config-version:|Release version:)[^\r\n]*\*/$`)

var mergeChecks = []preflightCheck{
	{"type merge", "merge is unavailable"},
}

var edgeOSChecks = []preflightCheck{
	{"type commit-confirm", "commit-confirm is unavailable"},
	{"type load", "load is unavailable"},
	{"type confirm", "confirm is unavailable"},
	{"test -x /opt/vyatta/sbin/vyatta-save-config.pl", "configuration save utility is unavailable"},
	{"grep -Fq '/var/run/confirm.job' /opt/vyatta/sbin/vyatta-config-mgmt.pl", "cannot verify rollback job tracking"},
	{"sudo -n atq", "cannot inspect pending rollback jobs"},
	{"test -r /config/config.boot", "cannot read the saved configuration"},
}

func prepareEdgeOS(ctx context.Context, s *session) error {
	if err := s.checkPrerequisites(ctx, edgeOSChecks); err != nil {
		return err
	}
	return readEdgeOSMetadata(ctx, s)
}

func readEdgeOSMetadata(ctx context.Context, s *session) error {
	const script = `grep -E 'Warning:|vyatta-config-version:|Release version:' /config/config.boot || [ $? -eq 1 ]`
	result, err := s.run(ctx, deployment.StagePrepare, s.withConfigurationSession(script))
	if err != nil {
		return err
	}
	s.metadata = bytes.Join(edgeOSMetadataLine.FindAll(result.Stdout, -1), []byte("\n"))
	if !bytes.Contains(s.metadata, []byte("vyatta-config-version:")) {
		return stageError(deployment.StagePrepare, deployment.FailureReason("saved EdgeOS configuration lacks firmware metadata"))
	}
	return nil
}

// Exports from show can omit the version footer required by the firmware loader.
func addEdgeOSMetadata(content, metadata []byte) []byte {
	if len(metadata) == 0 || bytes.Contains(content, []byte("vyatta-config-version:")) {
		return content
	}
	return bytes.Join([][]byte{content, metadata, nil}, []byte("\n"))
}
