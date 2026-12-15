package vyatta

import "github.com/ammesonb/ubiquiti-config-generator/internal/sshclient"

// CommandError pairs an SSH failure with the device command output needed to diagnose it.
type CommandError struct {
	Result sshclient.Result
	Err    error
}

func (e *CommandError) Error() string { return "device command failed" }
func (e *CommandError) Unwrap() error { return e.Err }
