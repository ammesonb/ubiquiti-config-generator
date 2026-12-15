package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManualTestFiles(t *testing.T) {
	for _, footer := range []string{"", `/* === vyatta-config-version: "system@1" === */`, `// vyos-config-version: "system@1"`} {
		baseline := []byte("interfaces { ethernet eth0 { address 10.16.32.111/24 } }\n" + footer)
		files, err := manualTestFiles(baseline)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(files[2].content, baseline) {
			t.Fatal("management configuration changed")
		}
		a, b := string(files[0].content), string(files[1].content)
		for _, value := range []string{"ubq-retained.invalid", "192.0.2.10", "ubq-removed.invalid"} {
			if !strings.Contains(a, value) {
				t.Fatalf("A missing %s", value)
			}
		}
		for _, value := range []string{"ubq-retained.invalid", "192.0.2.11", "ubq-added.invalid", footer} {
			if !strings.Contains(b, value) {
				t.Fatalf("B missing %s", value)
			}
		}
		if strings.Contains(b, "ubq-removed.invalid") {
			t.Fatal("B retained deleted mapping")
		}
	}
	for _, bad := range []string{"", " \n", "system { host-name ubq-retained.invalid }"} {
		if _, err := manualTestFiles([]byte(bad)); err == nil {
			t.Fatal("accepted empty or conflicting management file")
		}
	}
}

func TestGenerateTestFilesCommand(t *testing.T) {
	root := t.TempDir()
	baseline := filepath.Join(root, "management.boot")
	original := []byte("system { host-name orthanc }\n")
	if err := os.WriteFile(baseline, original, 0o600); err != nil {
		t.Fatal(err)
	}
	outputDir := filepath.Join(root, "generated")
	args := []string{"--generate-test-files", "--merge-file", baseline, "--output-dir", outputDir}
	var output bytes.Buffer
	streams := Streams{Output: &output, Error: &output}
	if code := Run(context.Background(), args, streams); code != 0 {
		t.Fatalf("code %d: %s", code, output.String())
	}
	for _, name := range []string{"test-a.boot", "test-b.boot", "manual-testing.boot"} {
		content, err := os.ReadFile(filepath.Join(outputDir, name))
		if err != nil {
			t.Fatal(err)
		}
		if name == "manual-testing.boot" && !bytes.Equal(content, original) {
			t.Fatal("management file changed")
		}
	}
	sentinel := filepath.Join(outputDir, "test-a.boot")
	if err := os.WriteFile(sentinel, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := Run(context.Background(), args, streams); code == 0 {
		t.Fatal("accepted existing output directory")
	}
	content, err := os.ReadFile(sentinel)
	if err != nil || string(content) != "keep" {
		t.Fatal("overwrote existing file")
	}
}
