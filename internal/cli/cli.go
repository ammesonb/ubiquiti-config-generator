package cli

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/ammesonb/ubiquiti-config-generator/internal/deployment"
	"github.com/ammesonb/ubiquiti-config-generator/internal/edgeos"
	"github.com/ammesonb/ubiquiti-config-generator/internal/logging"
	"github.com/ammesonb/ubiquiti-config-generator/internal/vyatta"
	"github.com/ammesonb/ubiquiti-config-generator/internal/vyos"
)

const usageText = `Usage: ubiquiti-config-generator deploy FILE [--device TYPE] --host HOST:PORT --user USER --identity KEY --known-hosts FILE [--confirm-timeout 5m] [--save]
       ubiquiti-config-generator --test [--device TYPE] --base-file FILE --host HOST:PORT --user USER --ssh-agent --known-hosts FILE
       ubiquiti-config-generator --generate-test-files --base-file FILE --output-dir NEW_DIRECTORY

--device selects the device type: vyos (default) or edgeos.
--debug prints failed device command output to stderr, which can expose credentials and configuration.
Verify connectivity and intended settings on the device before accepting the changes.
Without acceptance, the device's rollback timer remains enabled.
--save persists the configuration only after acceptance. Interactive input is required.`

// Streams supplies the terminal used to review and accept a deployment.
type Streams struct {
	Input       io.Reader
	Output      io.Writer
	Error       io.Writer
	Interactive bool
}

// Run deploys a complete configuration, returning a process exit status.
func Run(ctx context.Context, args []string, streams Streams) int {
	errorsLog := logging.New(streams.Error)
	if len(args) > 0 && args[0] == "--test" {
		args = append([]string{"deploy", "--test"}, args[1:]...)
	}
	if len(args) > 0 && args[0] == "--generate-test-files" {
		return generateTestFiles(args[1:], streams)
	}
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		_, _ = fmt.Fprintln(streams.Output, usageText)
		return 0
	}
	if args[0] != "deploy" {
		_ = errorsLog.Error("expected deploy subcommand")
		return 2
	}
	options, err := parseDeployOptions(args[1:], streams.Error)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		_ = errorsLog.Error(err.Error())
		return 2
	}
	if !streams.Interactive {
		_ = errorsLog.Error("deployment requires an interactive terminal for confirmation")
		return 2
	}
	request, sshConfig, err := loadDeployment(options)
	if err != nil {
		_ = errorsLog.Error(err.Error())
		return 2
	}
	var dialer deployment.Dialer = vyos.Dialer{SSH: sshConfig}
	if options.Device == "edgeos" {
		dialer = edgeos.Dialer{SSH: sshConfig}
	}
	log := logging.New(streams.Output)
	if options.Debug {
		_ = errorsLog.Warn("Debug output may contain credentials and complete configurations. Keep this terminal and its logs private.")
	}
	verifier := accessVerifier{sshConfig: sshConfig}
	runner := deployment.Runner{Dialer: dialer, Verify: verifier.Verify, Progress: func(stage deployment.Stage) { _ = log.Info("Deployment: " + string(stage)) }}
	if options.Test {
		files, err := readTestFiles(options.BaseFile)
		if err != nil {
			_ = errorsLog.Error(err.Error())
			return 2
		}
		approve := approval(streams, false)
		for _, file := range files {
			_ = log.Info("Deploying generated " + file.name)
			request.Artifact = deployment.Artifact{Content: file.content}
			verifier.TestFile = file
			outcome, err := runner.Deploy(ctx, request, approve)
			if code := report(streams, outcome, err, options.Debug); code != 0 {
				return code
			}
		}
		_ = log.Info("A/B deployment checks passed: addition, change, deletion, and fresh SSH access.")
		return 0
	}
	outcome, err := runner.Deploy(ctx, request, approval(streams, options.Save))
	return report(streams, outcome, err, options.Debug)
}

func approval(streams Streams, save bool) deployment.Approval {
	reader := bufio.NewReader(streams.Input)
	return func(ctx context.Context) <-chan deployment.Decision {
		decisions := make(chan deployment.Decision, 1)
		policy := "**IMPORTANT**: Accepting changes will disable rollback, requires restart to revert."
		if save {
			policy = "**WARNING**: Accepting changes will disable rollback and automatically persist the configuration."
		}
		log := logging.New(streams.Output)
		err := log.Info("Changes are active. Check device connectivity and intended settings now.")
		if err == nil {
			if save {
				err = log.Warn(policy)
			} else {
				err = log.Info(policy)
			}
		}
		if err == nil {
			_, err = fmt.Fprintln(streams.Output, "Confirm these changes? [y/N]")
		}

		if err != nil {
			decisions <- deployment.Decision{Err: err}
			return decisions
		}
		// Stdin reads cannot be canceled portably. A buffered reply lets this one-shot
		// command exit on timeout without waiting for another line of input.
		go func() {
			line, err := reader.ReadString('\n')
			if errors.Is(err, io.EOF) {
				err = nil
				line = ""
			}
			if ctx.Err() != nil {
				return
			}
			answer := strings.ToLower(strings.TrimSpace(line))
			decisions <- deployment.Decision{Accepted: answer == "y" || answer == "yes", Err: err}
		}()
		return decisions
	}
}

func report(streams Streams, outcome deployment.Outcome, err error, debug bool) int {
	log := logging.New(streams.Output)
	errorsLog := logging.New(streams.Error)
	if outcome.Saved {
		_ = log.Info("Configuration confirmed and saved across restart.")
	} else if outcome.Confirmed && err == nil {
		_ = log.Info("Configuration confirmed without saving across restart.")
	} else if outcome.Confirmed {
		_ = log.Warn("Configuration confirmed, but the requested save failed - check for inconsistencies!")
	}
	if err == nil {
		return 0
	}
	_ = errorsLog.Error(err.Error())
	if outcome.RollbackAfterFailure != deployment.RollbackUnchecked {
		_ = errorsLog.Warn("Some changes may already be active. Check the running configuration before retrying or saving.")
		switch outcome.RollbackAfterFailure {
		case deployment.RollbackPending:
			_ = errorsLog.Warn("The device reports a pending rollback. This command left it armed.")
		case deployment.RollbackNotPending:
			_ = errorsLog.Warn("The device reports no pending rollback. Verify recovery before proceeding.")
		case deployment.RollbackUnknown:
			_ = errorsLog.Warn("Could not verify whether rollback is pending. Check the device directly.")
		}
	}
	var command *vyatta.CommandError
	if debug && errors.As(err, &command) {
		if output := command.Diagnostics(); output != "" {
			_ = errorsLog.Debug("Device output\n" + output)
		}
	}
	switch {
	case errors.Is(err, deployment.ErrDeclined):
		_ = errorsLog.Warn("Changes were not accepted. Automatic rollback remains enabled.")
	case errors.Is(err, deployment.ErrConfirmationEnded):
		_ = errorsLog.Warn("Confirmation is no longer pending. Inspect the device to determine its current configuration.")
	}
	if !outcome.Confirmed && outcome.RollbackAfterFailure == deployment.RollbackUnchecked {
		_ = errorsLog.Warn("This command did not confirm the changes. Inspect device state before retrying; rollback may still be pending.")
	}
	return 1
}
