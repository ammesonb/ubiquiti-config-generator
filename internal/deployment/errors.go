package deployment

import (
	"context"
	"errors"
)

type Stage string

const (
	StageConnect    Stage = "connect"
	StagePrepare    Stage = "prepare configuration session"
	StageAwaitReady Stage = "wait for session readiness"
	StageUpload     Stage = "upload"
	StageLoad       Stage = "load"
	StageMerge      Stage = "merge"
	StageCommit     Stage = "commit"
	StageInspect    Stage = "inspect"
	StageApproval   Stage = "await confirmation"
	StageConfirm    Stage = "confirm"
	StageSave       Stage = "save"
	StageCleanup    Stage = "cleanup"
)

// FailureReason is safe to display. Use only fixed descriptions, since device output can contain credentials.
type FailureReason string

func (r FailureReason) Error() string { return string(r) }

// StageError associates a failure with the deployment step that encountered it.
type StageError struct {
	Stage Stage
	Err   error
}

func (e *StageError) Error() string {
	// Omit the underlying error text because device diagnostics can contain credentials.
	message := "deployment " + string(e.Stage) + " failed"
	switch e.Stage {
	case StageConnect:
		message = "Device connection failed"
	case StagePrepare:
		message = "Configuration session preparation failed"
	case StageAwaitReady:
		message = "Configuration session did not become ready"
	}
	if errors.Is(e.Err, context.DeadlineExceeded) {
		return message + ": context deadline exceeded"
	}
	if errors.Is(e.Err, context.Canceled) {
		return message + ": context canceled"
	}
	var reason FailureReason
	if errors.As(e.Err, &reason) {
		return message + ": " + reason.Error()
	}
	return message
}

func (e *StageError) Unwrap() error { return e.Err }
