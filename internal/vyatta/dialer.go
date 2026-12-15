package vyatta

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"strconv"
	"strings"

	"github.com/ammesonb/ubiquiti-config-generator/internal/deployment"
	"github.com/ammesonb/ubiquiti-config-generator/internal/sshclient"
)

type Dialer struct {
	SSH      sshclient.Config
	Firmware Firmware
}

var _ deployment.Dialer = Dialer{}

// Dial prepares a configuration session using the selected firmware commands.
func (d Dialer) Dial(ctx context.Context) (deployment.Session, error) {
	commands, err := commandsFor(d.Firmware)
	if err != nil {
		return nil, stageError(deployment.StagePrepare, err)
	}
	cfg := d.SSH.WithDefaults()
	client, err := sshclient.Dial(ctx, cfg)
	if err != nil {
		return nil, stageError(deployment.StageConnect, err)
	}
	ctx, cancel := context.WithTimeout(ctx, cfg.CommandTimeout)
	defer cancel()
	// Until preparation succeeds, this connection belongs to Dial and can be discarded on cancellation.
	// After the session is ready, unregister this failsafe to ensure we do NOT close the connection.
	skipClose := context.AfterFunc(ctx, func() { _ = client.Close() })
	s := newSession(client)
	s.commands = commands
	err = s.startConfigurationSession(ctx, client)
	if err == nil && commands.preflight != nil {
		err = commands.preflight(ctx, s)
	}
	unregistered := skipClose()
	if err == nil && (!unregistered || ctx.Err() != nil) {
		err = stageError(deployment.StageAwaitReady, ctx.Err())
	}
	if err != nil {
		_ = client.Close()
		return nil, err
	}
	return s, nil
}

func (s *session) startConfigurationSession(ctx context.Context, client *sshclient.Client) (err error) {
	stage := deployment.StagePrepare
	defer func() {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		err = stageError(stage, err)
	}()
	shell, err := client.NewSession(ctx)
	if err != nil {
		return err
	}
	s.shell = shell
	s.shellInput, err = shell.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := shell.StdoutPipe()
	if err != nil {
		return err
	}
	shell.Stderr = io.Discard
	if err := shell.Start("/bin/vbash -c " + quoteShellArgument(s.commands.startup) + " -- " + quoteShellArgument(s.directory())); err != nil {
		return err
	}
	s.shellDone = make(chan struct{})
	go func() { s.shellErr = shell.Wait(); close(s.shellDone) }()
	stage = deployment.StageAwaitReady
	return s.waitForSessionReady(ctx, stdout)
}

func (s *session) waitForSessionReady(ctx context.Context, stdout io.Reader) error {
	ready := make(chan string, 1)
	go func() {
		// Keep draining after readiness so later shell output cannot block the persistent process.
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			if id, ok := strings.CutPrefix(scanner.Text(), "UBQ_READY:"); ok {
				select {
				case ready <- id:
				default:
				}
			}
		}
	}()
	select {
	case id := <-ready:
		pid, err := strconv.Atoi(id)
		if err != nil || pid <= 0 {
			return deployment.FailureReason("invalid configuration session process ID")
		}
		s.configurationSessionPID = id
		return nil
	case <-s.shellDone:
		return errors.Join(deployment.FailureReason("configuration shell exited before readiness"), s.shellErr)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func newSession(client transport) *session {
	return &session{commands: vyOSCommands, client: client, id: "ubq-" + rand.Text(), files: make(map[deployment.RemoteFile]bool)}
}
