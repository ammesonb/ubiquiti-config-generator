package vyatta

import (
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/ammesonb/ubiquiti-config-generator/internal/deployment"
	"github.com/ammesonb/ubiquiti-config-generator/internal/sshclient"
	"golang.org/x/crypto/ssh"
)

var _ deployment.Session = (*session)(nil)

type transport interface {
	Run(context.Context, string, []byte) (sshclient.Result, error)
	RunWithPTY(context.Context, string) (sshclient.Result, error)
	Close() error
}

type session struct {
	client                  transport
	commands                firmwareCommands
	id                      string
	files                   map[deployment.RemoteFile]bool
	staged                  bool
	committed               bool
	confirmed               bool
	closed                  bool
	closeErr                error
	configurationSessionPID string
	rollbackJob             string
	metadata                []byte
	shell                   *ssh.Session
	shellInput              io.WriteCloser
	shellDone               chan struct{}
	shellErr                error
}

func (s *session) directory() string { return "/tmp/" + s.id }

// Upload stores a private configuration file, adding firmware metadata when required and absent.
func (s *session) Upload(ctx context.Context, artifact deployment.Artifact) (deployment.RemoteFile, error) {
	s.staged = false
	if s.closed {
		return "", stageError(deployment.StageUpload, errors.New("session is closed"))
	}
	file := deployment.RemoteFile(s.directory() + "/candidate-" + strconv.Itoa(len(s.files)) + ".boot")
	// Track the path before writing so cleanup can remove a partial upload.
	s.files[file] = false
	content := artifact.Content
	if s.commands.prepareUpload != nil {
		content = s.commands.prepareUpload(content, s.metadata)
	}
	_, err := s.execute(ctx, deployment.StageUpload, "umask 077; cat > "+quoteShellArgument(string(file)), content)
	if err != nil {
		return "", err
	}
	s.files[file] = true
	return file, nil
}

// LoadCandidate replaces staged settings with the uploaded file without changing the running configuration.
func (s *session) LoadCandidate(ctx context.Context, file deployment.RemoteFile) error {
	return s.stageCandidate(ctx, file, deployment.StageLoad, "load")
}

// MergeCandidate stages incremental changes while retaining settings omitted from the file.
func (s *session) MergeCandidate(ctx context.Context, file deployment.RemoteFile) error {
	return s.stageCandidate(ctx, file, deployment.StageMerge, "merge")
}

func (s *session) stageCandidate(ctx context.Context, file deployment.RemoteFile, stage deployment.Stage, command string) error {
	s.staged, s.committed, s.confirmed = false, false, false
	if !s.files[file] {
		return stageError(stage, errors.New("file was not uploaded by this session"))
	}
	if stage == deployment.StageMerge {
		if err := s.checkPrerequisites(ctx, mergeChecks); err != nil {
			return err
		}
	}
	_, err := s.run(ctx, stage, s.withConfigurationSession(
		s.commands.requireNoPendingRollback,
		requireSuccess(shellCommand(command, string(file))),
	))
	s.staged = err == nil
	return err
}

// CommitConfirmed applies staged changes and arms rollback unless they are confirmed in time.
func (s *session) CommitConfirmed(ctx context.Context, timeout time.Duration) error {
	if timeout < time.Minute || timeout%time.Minute != 0 {
		return stageError(deployment.StageCommit, errors.New("confirmation timeout must be a positive whole number of minutes"))
	}
	if !s.staged {
		return stageError(deployment.StageCommit, errors.New("no successfully staged candidate"))
	}
	s.staged, s.committed, s.confirmed = false, false, false
	s.rollbackJob = ""
	_, err := s.run(ctx, deployment.StageCommit, s.commitScript(timeout))
	s.committed = err == nil
	return err
}

// ReadActiveConfiguration snapshots the running settings without changing the saved startup configuration.
func (s *session) ReadActiveConfiguration(ctx context.Context) (deployment.Configuration, error) {
	file := s.directory() + "/active.boot"
	result, err := s.run(ctx, deployment.StageInspect, s.withConfigurationSession(
		requireSuccess(shellCommand("rm -f --", file)),
		requireSuccess(discardStdout(s.commands.save(file))),
		requireSuccess(shellCommand("sudo cat --", file)),
	))
	if err != nil {
		return nil, err
	}
	return deployment.Configuration(result.Stdout), nil
}

// ConfirmationPending checks whether the device is still waiting for acceptance.
func (s *session) ConfirmationPending(ctx context.Context) (bool, error) {
	result, err := s.run(ctx, deployment.StageInspect, s.commands.pending)
	if err != nil {
		return false, err
	}
	job := strings.TrimSpace(string(result.Stdout))
	if (s.commands.jobIdentity && job == "") || (!s.commands.jobIdentity && job == "clear") {
		return false, nil
	}
	if s.commands.jobIdentity && !validJobID.MatchString(job) {
		return false, stageError(deployment.StageInspect, errors.New("invalid rollback job ID"))
	}
	if s.commands.jobIdentity && s.rollbackJob != "" && job != s.rollbackJob {
		return false, stageError(deployment.StageInspect, errors.New("rollback job changed outside this deployment"))
	}
	if !s.commands.jobIdentity && job != "pending" {
		return false, stageError(deployment.StageInspect, errors.New("unrecognized confirmation state"))
	}
	return true, nil
}

// Confirm accepts this session's committed changes by disabling their rollback timer.
func (s *session) Confirm(ctx context.Context) error {
	if !s.committed {
		return stageError(deployment.StageConfirm, errors.New("no successful commit awaiting confirmation in this session"))
	}
	s.committed, s.confirmed = false, false
	_, err := s.run(ctx, deployment.StageConfirm, s.withConfigurationSession(
		s.commands.confirm(s.rollbackJob),
		s.commands.requireNoPendingRollback,
	))

	s.confirmed = err == nil
	return err
}

// Save persists the confirmed configuration for use after restart.
func (s *session) Save(ctx context.Context) error {
	if !s.confirmed {
		return stageError(deployment.StageSave, errors.New("configuration has not been confirmed by this session"))
	}
	_, err := s.run(ctx, deployment.StageSave, s.withConfigurationSession(
		s.commands.requireNoPendingRollback,
		requireSuccess(s.commands.save("/config/config.boot")),
	))
	return err
}

// Close releases session resources without accepting or persisting pending changes.
func (s *session) Close(ctx context.Context) error {
	if s.closed {
		return s.closeErr
	}
	paths := []string{s.directory() + "/active.boot"}
	for file := range s.files {
		paths = append(paths, string(file))
	}
	_, cleanupErr := s.run(ctx, deployment.StageCleanup, shellScript(
		s.configurationEnvironment(),
		"status=0",
		"cli-shell-api teardownSession || status=1",
		shellCommand("rm -f --", paths...)+" || status=1",
		shellCommand("rmdir --", s.directory())+" || status=1",
		`builtin exit "$status"`,
	))
	s.closed = true
	var shellErr error
	if s.shell != nil {
		_ = s.shellInput.Close()
		wait, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		select {
		case <-s.shellDone:
			shellErr = s.shellErr
		case <-wait.Done():
			shellErr = wait.Err()
		}
	}
	s.closeErr = stageError(deployment.StageCleanup, errors.Join(cleanupErr, shellErr, s.client.Close()))
	return s.closeErr
}

func (s *session) withConfigurationSession(commands ...string) string {
	// Set the session environment before sourcing helpers that make its variables read-only.
	// Route setup output to stderr so it cannot contaminate the command's stdout.
	return shellScript(
		"{",
		s.configurationEnvironment(),
		requireSuccess("cli-shell-api inSession"),
		s.commands.loadCommandDefinitions,
		"} >&2",
		shellScript(commands...),
	)
}

func (s *session) configurationEnvironment() string {
	return shellScript(
		requireSuccess("session_env=$("+shellCommand("cli-shell-api getSessionEnv", s.configurationSessionPID)+")"),
		`eval "$session_env"`,
	)
}

func (s *session) run(ctx context.Context, stage deployment.Stage, script string) (sshclient.Result, error) {
	return s.execute(ctx, stage, "/bin/bash -s", []byte(script))
}

func (s *session) execute(ctx context.Context, stage deployment.Stage, command string, input []byte) (sshclient.Result, error) {
	if s.closed {
		return sshclient.Result{}, stageError(stage, errors.New("session is closed"))
	}
	if stage != deployment.StageCleanup && stage != deployment.StageInspect && s.shellDone != nil {
		select {
		case <-s.shellDone:
			return sshclient.Result{}, stageError(stage, errors.Join(errors.New("configuration shell exited"), s.shellErr))
		default:
		}
	}
	var result sshclient.Result
	var err error
	if stage == deployment.StageCommit && s.commands.commitRequiresPTY {
		// Keep the script out of terminal input so prompts cannot consume shell commands.
		result, err = s.client.RunWithPTY(ctx, shellCommand("/bin/bash -c", string(input)))
	} else {
		result, err = s.client.Run(ctx, command, input)
	}
	if stage == deployment.StageCommit {
		job, reason := checkCommit(result, err, s.commands.jobIdentity)
		if reason != "" {
			err = errors.Join(reason, err)
		} else {
			s.rollbackJob = job
		}
	}
	if err != nil {
		err = &CommandError{Result: result, Err: err}
	}
	return result, stageError(stage, err)
}

func stageError(stage deployment.Stage, err error) error {
	if err == nil {
		return nil
	}
	return &deployment.StageError{Stage: stage, Err: err}
}
