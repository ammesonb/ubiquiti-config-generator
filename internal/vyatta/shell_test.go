package vyatta

import (
	"bytes"
	"context"
	"errors"
	"math/rand/v2"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ammesonb/ubiquiti-config-generator/internal/deployment"
)

func runBash(t *testing.T, script string) ([]byte, []byte) {
	t.Helper()
	bash := "bash"
	if runtime.GOOS == "windows" {
		t.Skip("requires Linux Bash byte semantics, run with make test-docker")
	}
	if _, err := exec.LookPath(bash); err != nil {
		t.Skip("shell behavior tests require Bash")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bash, "--noprofile", "--norc", "-s")
	cmd.Dir = t.TempDir()
	cmd.Stdin = strings.NewReader(script)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("Bash failed: %v\n%s", err, stderr.Bytes())
	}
	return stdout.Bytes(), stderr.Bytes()
}

func TestPreflightScriptReportsOnlyFailureMessages(t *testing.T) {
	stdout, stderr := runBash(t, preflightScript([]preflightCheck{
		{"echo secret >&2 && false", "can't read $HOME (100%)"},
		{"echo private", "unexpected failure"},
		{"exit 1", "second failure"},
	}))
	if string(stdout) != "can't read $HOME (100%)\nsecond failure\nUBQ_PREFLIGHT:failed\n" || len(stderr) != 0 {
		t.Fatalf("unexpected preflight output: %q, %q", stdout, stderr)
	}
}

func TestPreflightScriptReportsSuccess(t *testing.T) {
	stdout, stderr := runBash(t, preflightScript([]preflightCheck{{"echo private", "unexpected failure"}}))
	if string(stdout) != "UBQ_PREFLIGHT:passed\n" || len(stderr) != 0 {
		t.Fatalf("unexpected preflight output: %q, %q", stdout, stderr)
	}
}

func TestEdgeOSCommitCheckpoints(t *testing.T) {
	s := newEdgeOSSession(&edgeOSTransport{})
	s.commands.loadCommandDefinitions = ""
	s.commands.requireNoPendingRollback = "true"
	s.commands.requirePendingRollback = "job=42"
	script := shellScript(
		`cli-shell-api() { [ "$1" != sessionChanged ]; }`,
		`commit-confirm() { read -r answer && [ "$answer" = y ] && echo "native output"; }`,
		s.commitScript(time.Minute),
	)
	stdout, _ := runBash(t, shellCommand("/bin/bash -c", script))
	want := strings.Join([]string{sessionReady, rollbackClear, "native output", commitReturned, candidateApplied, rollbackVerified, "UBQ_ROLLBACK_JOB:42"}, " ")
	if strings.Join(strings.Fields(string(stdout)), " ") != want {
		t.Fatalf("unexpected commit output %q", stdout)
	}
}

func TestCandidateStatusRequiresExplicitCleanResult(t *testing.T) {
	for _, tc := range []struct{ status, want string }{
		{"0", "UBQ_COMMIT:unapplied"},
		{"1", "verified"},
		{"2", ""},
		{"127", ""},
	} {
		stdout, _ := runBash(t, shellScript(
			"cli-shell-api() { return "+tc.status+"; }",
			"(", verifyCandidateApplied, "echo verified", ")", "true",
		))
		if got := strings.TrimSpace(string(stdout)); got != tc.want {
			t.Fatalf("sessionChanged returned %s, got %q", tc.status, got)
		}
	}
}

func TestVyOSRollbackGuards(t *testing.T) {
	for _, test := range []struct{ state, want string }{
		{"active", "pending"}, {"inactive", "clear"}, {"failed", ""}, {"unknown", ""}, {"", ""},
	} {
		script := shellScript(
			"reported="+quoteShellArgument(test.state),
			`systemctl() { echo "$reported"; [ "$reported" = active ]; }`,
			"(",
			vyOSCommands.requirePendingRollback,
			"printf pending",
			")",
			"(",
			vyOSCommands.requireNoPendingRollback,
			"printf clear",
			")",
			"true",
		)
		stdout, _ := runBash(t, script)
		if string(stdout) != test.want {
			t.Errorf("state %q allowed %q, want %q", test.state, stdout, test.want)
		}
	}
}

func TestRequiredCommandStopsScriptAndPreservesDiagnostics(t *testing.T) {
	script := shellScript(
		"exit() { echo overridden; }",
		"save() { echo noise; echo diagnostic >&2; return 2; }",
		"(",
		requireSuccess(discardStdout("save")),
		"echo continued",
		")",
		`printf '%s' "$?"`,
	)
	stdout, stderr := runBash(t, script)
	if string(stdout) != "1" || string(stderr) != "diagnostic\n" {
		t.Fatalf("unexpected failure handling: stdout %q, stderr %q", stdout, stderr)
	}
}

func TestShellArgumentRoundTrip(t *testing.T) {
	values := []string{
		"", "plain", "two words", "\t\r\n", "'", "\"", "\\", "a'b\"c",
		"$HOME ${HOME} $((1+2))", "$(printf INJECTED >&2)", "`printf INJECTED >&2`",
		"'; printf INJECTED >&2; #", "\"; printf INJECTED >&2; #",
		"a && printf INJECTED >&2", "a || printf INJECTED >&2", "a | cat",
		"> file < input 2>&1", "* ? [abc] {a,b} ~", "--help", "# comment",
		"line one\n$(printf INJECTED >&2)\nline three", "café 路由器 🚀",
	}
	// NUL is excluded because a shell argument cannot represent it.
	for b := 1; b < 256; b++ {
		values = append(values, string([]byte{byte(b)}))
	}
	rng := rand.New(rand.NewPCG(1, 2))
	for range 1000 {
		value := make([]byte, rng.IntN(128))
		for i := range value {
			value[i] = byte(1 + rng.IntN(255))
		}
		values = append(values, string(value))
	}
	var script strings.Builder
	var expected bytes.Buffer
	for _, value := range values {
		script.WriteString(shellCommand("printf '%s\\0'", value) + "\n")
		expected.WriteString(value)
		expected.WriteByte(0)
	}
	stdout, stderr := runBash(t, script.String())
	if !bytes.Equal(stdout, expected.Bytes()) || len(stderr) != 0 {
		parts := bytes.Split(stdout, []byte{0})
		for i, value := range values {
			if i >= len(parts) {
				t.Fatalf("missing argument %d", i)
			}
			if string(parts[i]) != value {
				t.Fatalf("argument %d changed: want %q, got %q; stderr %q", i, value, parts[i], stderr)
			}
		}
		t.Fatalf("unexpected shell output: stderr %q", stderr)
	}
}

func TestEdgeOSLoadsCommandsInExistingSession(t *testing.T) {
	s := newEdgeOSSession(nil)
	s.configurationSessionPID = "123"
	script := `cli-shell-api() {
  if [ "$1" = getSessionEnv ]; then printf 'readonly session_id=%s' "$2"; fi
}
source() {
  [ "$1" = /etc/bash_completion.d/vyatta-cfg ] || return 1
  [ "$_OFR_CONFIGURE" = ok ] && [ "$session_id" = 123 ] || return 1
  load() { printf '%s' "$session_id"; }
}
` + s.withConfigurationSession("load")
	stdout, _ := runBash(t, script)
	if string(stdout) != "123" {
		t.Fatalf("load used unexpected session %q", stdout)
	}
}

func TestSessionSetupOutputDoesNotEnterConfiguration(t *testing.T) {
	s := newSession(nil)
	s.configurationSessionPID = "123"
	script := `cli-shell-api() {
  if [ "$1" = getSessionEnv ]; then printf 'export TEST_SESSION=ready'; else echo session-noise; fi
}
source() { echo helper-noise; }
` + s.withConfigurationSession("printf '%s' \"configuration:$TEST_SESSION\"\n")
	stdout, stderr := runBash(t, script)
	if string(stdout) != "configuration:ready" {
		t.Fatalf("setup contaminated the configuration: %q", stdout)
	}
	if !strings.Contains(string(stderr), "session-noise") || !strings.Contains(string(stderr), "helper-noise") {
		t.Fatal("setup diagnostics were lost")
	}
}

func TestSessionReadinessTimeout(t *testing.T) {
	s := newSession(nil)
	s.shellDone = make(chan struct{})
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	err := stageError(deployment.StageAwaitReady, s.waitForSessionReady(ctx, strings.NewReader("")))
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "did not become ready") || !strings.Contains(err.Error(), "context deadline exceeded") {
		t.Fatalf("readiness timeout lost its operation or cause: %v", err)
	}
}
