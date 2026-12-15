package cli

import (
	"io"
	"testing"
)

func TestTestModeRequiresManagementAndPreservesRecovery(t *testing.T) {
	args := []string{"--test", "--device", "edgeos", "--host", "10.16.32.111:12244", "--user", "celebrimbor", "--ssh-agent", "--known-hosts", "hosts", "--merge-file", "management.boot"}
	options, err := parseDeployOptions(args, io.Discard)
	if err != nil || !options.Test || !options.SSHAgent || options.Device != "edgeos" {
		t.Fatalf("options=%+v err=%v", options, err)
	}
	if _, err := parseDeployOptions(append(args, "--save"), io.Discard); err == nil {
		t.Fatal("test mode allowed overwriting recovery configuration")
	}
}

func TestTestMappingVerification(t *testing.T) {
	files, err := manualTestFiles([]byte("system {}"))
	if err != nil {
		t.Fatal(err)
	}
	files[1].name = "renamed.boot"
	a := "set system static-host-mapping host-name ubq-retained.invalid inet '192.0.2.10'\nset system static-host-mapping host-name ubq-removed.invalid inet '192.0.2.20'\n"
	b := "set system static-host-mapping host-name ubq-retained.invalid inet '192.0.2.11'\nset system static-host-mapping host-name ubq-added.invalid inet '192.0.2.30'\n"
	if err := verifyTestMappings(a, files[0]); err != nil {
		t.Fatal(err)
	}
	if err := verifyTestMappings(b, files[1]); err != nil {
		t.Fatal(err)
	}
	if err := verifyTestMappings(a, files[1]); err == nil {
		t.Fatal("accepted old state")
	}
	if err := verifyTestMappings(b+"set system static-host-mapping host-name ubq-removed.invalid inet '192.0.2.20'\n", files[1]); err == nil {
		t.Fatal("accepted undeleted mapping")
	}
}
