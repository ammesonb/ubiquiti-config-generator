package edgeos

import (
	"context"

	"github.com/ammesonb/ubiquiti-config-generator/internal/deployment"
	"github.com/ammesonb/ubiquiti-config-generator/internal/sshclient"
	"github.com/ammesonb/ubiquiti-config-generator/internal/vyatta"
)

type Dialer struct{ SSH sshclient.Config }

// Dial prepares a configuration session for EdgeOS.
func (d Dialer) Dial(ctx context.Context) (deployment.Session, error) {
	return (vyatta.Dialer{SSH: d.SSH, Firmware: vyatta.EdgeOS}).Dial(ctx)
}

type CommandError = vyatta.CommandError
