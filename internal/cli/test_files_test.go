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
		prefix := "interfaces { ethernet eth0 { address 10.16.32.111/24 } }\nsystem {\n"
		suffix := "    host-name router\n}\n" + footer
		baseline := []byte(prefix + suffix)
		files, err := manualTestFiles(baseline)
		if err != nil {
			t.Fatal(err)
		}
		if len(files) != 2 || string(baseline) != prefix+suffix {
			t.Fatal("expected two independent files and an unchanged baseline")
		}
		for _, file := range files {
			if !strings.HasPrefix(string(file.content), prefix+"    static-host-mapping {\n") || !strings.HasSuffix(string(file.content), suffix) {
				t.Fatal("lost base settings or metadata")
			}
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
	for _, bad := range []string{"", " \n", "system { host-name ubq-retained.invalid }", "system { static-host-mapping { host-name UBQ-ADDED.INVALID {} } }",
		"other { system {} }", "system {} system {}", "system { static-host-mapping {} static-host-mapping {} }",
		"system {", "system {} }", "system { /* }", "system { \"unterminated }"} {
		if _, err := manualTestFiles([]byte(bad)); err == nil {
			t.Fatal("accepted empty or conflicting management file")
		}
	}
}

func TestInsertIntoExistingMappings(t *testing.T) {
	prefix := "// system {\r\nsystem {\r\n    description \"} \\\" {\"\r\n    /* static-host-mapping { */\r\n    static-host-mapping {\r\n"
	suffix := "        host-name existing.invalid {\r\n            inet 192.0.2.1\r\n        }\r\n    }\r\n}\r\n"
	files, err := manualTestFiles([]byte(prefix + suffix))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		got := string(file.content)
		if !strings.HasPrefix(got, prefix+"        host-name ubq-retained.invalid {\r\n") || !strings.HasSuffix(got, suffix) ||
			strings.Contains(strings.ReplaceAll(got, "\r\n", ""), "\n") {
			t.Fatal("expected insertion inside the existing block with CRLF line endings")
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
	args := []string{"--generate-test-files", "--base-file", baseline, "--output-dir", outputDir}
	var output bytes.Buffer
	streams := Streams{Output: &output, Error: &output}
	if code := Run(context.Background(), args, streams); code != 0 {
		t.Fatalf("code %d: %s", code, output.String())
	}
	entries, err := os.ReadDir(outputDir)
	if err != nil || len(entries) != 2 {
		t.Fatalf("expected two complete files, got %d: %v", len(entries), err)
	}
	for _, name := range []string{"test-a.boot", "test-b.boot"} {
		content, err := os.ReadFile(filepath.Join(outputDir, name))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(content, []byte("host-name orthanc")) || !bytes.Contains(content, []byte("static-host-mapping")) {
			t.Fatal("expected both base and generated settings")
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
