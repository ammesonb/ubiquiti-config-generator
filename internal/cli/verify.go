package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/ammesonb/ubiquiti-config-generator/internal/sshclient"
)

type accessVerifier struct {
	sshConfig sshclient.Config
	TestFile  testFile
}

// Verify opens a fresh connection because an existing session can survive loss of login access.
func (v *accessVerifier) Verify(ctx context.Context) error {
	client, err := sshclient.Dial(ctx, v.sshConfig)
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()
	result, err := client.Run(ctx, "/opt/vyatta/bin/vyatta-op-cmd-wrapper show configuration commands", nil)
	if err != nil {
		return err
	}
	if len(result.Stdout) == 0 {
		return errors.New("fresh SSH connection returned no active configuration")
	}
	if len(v.TestFile.content) == 0 {
		return nil
	}
	return verifyTestMappings(string(result.Stdout), v.TestFile)
}

func verifyTestMappings(config string, file testFile) error {
	if len(file.mappings) == 0 {
		return errors.New("test file has no expected host mappings")
	}
	found := map[string]string{}
	for _, line := range strings.Split(config, "\n") {
		fields := strings.Fields(line)
		for i := range fields {
			fields[i] = strings.Trim(fields[i], "'\"")
		}
		if len(fields) >= 5 && strings.Join(fields[:4], " ") == "set system static-host-mapping host-name" {
			if fields[4] == file.absent {
				return fmt.Errorf("deleted test mapping %s is still active", file.absent)
			}
			if len(fields) == 7 && fields[5] == "inet" {
				found[fields[4]] = fields[6]
			}
		}
	}
	for _, entry := range file.mappings {
		name, address := entry[0], entry[1]
		if found[name] != address {
			return fmt.Errorf("test mapping %s does not have the expected address", name)
		}
	}
	return nil
}
