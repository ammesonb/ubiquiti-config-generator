package cli

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/ammesonb/ubiquiti-config-generator/internal/logging"
)

func generateTestFiles(args []string, streams Streams) int {
	flags := flag.NewFlagSet("--generate-test-files", flag.ContinueOnError)
	flags.SetOutput(streams.Error)
	management := flags.String("merge-file", "", "required: management configuration to preserve unchanged")
	directory := flags.String("output-dir", "", "required: new directory for generated test files")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *management == "" || *directory == "" || flags.NArg() != 0 {
		_, _ = fmt.Fprintln(streams.Error, "--generate-test-files requires --merge-file and --output-dir, with no positional arguments")
		return 2
	}
	content, err := os.ReadFile(*management)
	if err != nil {
		_, _ = fmt.Fprintf(streams.Error, "--merge-file: %v\n", err)
		return 2
	}
	files, err := manualTestFiles(content)
	if err != nil {
		_, _ = fmt.Fprintln(streams.Error, err)
		return 2
	}
	// Exclusive directory creation prevents replacing an existing credential-bearing file.
	if err := os.Mkdir(*directory, 0o700); err != nil {
		_, _ = fmt.Fprintf(streams.Error, "--output-dir: %v\n", err)
		return 1
	}
	log := logging.New(streams.Output)
	for _, file := range files {
		target := filepath.Join(*directory, file.name)
		_ = log.Info(fmt.Sprintf("Writing %s", target))
		output, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			_, err = output.Write(file.content)
			err = errors.Join(err, output.Close())
		}
		if err != nil {
			_, _ = fmt.Fprintf(streams.Error, "write %s: %v\n", file.name, err)
			return 1
		}
	}
	_ = log.Info("Generated 2 test configurations and copied the management configuration unchanged.")
	return 0
}

type testFile struct {
	name     string
	content  []byte
	mappings [][2]string
	absent   string
}

func manualTestFiles(management []byte) ([]testFile, error) {
	if len(bytes.TrimSpace(management)) == 0 {
		return nil, errors.New("--merge-file is empty")
	}
	for _, name := range []string{"ubq-retained.invalid", "ubq-removed.invalid", "ubq-added.invalid"} {
		if bytes.Contains(management, []byte(name)) {
			return nil, fmt.Errorf("--merge-file already contains reserved test hostname %s", name)
		}
	}
	// A redirected 'show' has no firmware footer. Preserve one when supplied, without requiring it.
	metadataLines := regexp.MustCompile(`(?m)^(?://[^\r\n]*(?:Warning:|vyos-config-version:|Release version:)[^\r\n]*|/\*[^\r\n]*(?:Warning:|vyatta-config-version:|Release version:)[^\r\n]*\*/)\r?$`).FindAll(management, -1)
	metadata := bytes.Join(metadataLines, []byte("\n"))
	render := func(name string, entries [][2]string, absent string) testFile {
		var config strings.Builder
		config.WriteString("system {\n    static-host-mapping {\n")
		for _, entry := range entries {
			fmt.Fprintf(&config, "        host-name %s {\n            inet %s\n        }\n", entry[0], entry[1])
		}
		config.WriteString("    }\n}\n")
		if len(metadata) > 0 {
			config.WriteByte('\n')
			config.Write(metadata)
			config.WriteByte('\n')
		}
		return testFile{name: name, content: []byte(config.String()), mappings: entries, absent: absent}
	}
	return []testFile{
		render("test-a.boot", [][2]string{{"ubq-retained.invalid", "192.0.2.10"}, {"ubq-removed.invalid", "192.0.2.20"}}, "ubq-added.invalid"),
		render("test-b.boot", [][2]string{{"ubq-retained.invalid", "192.0.2.11"}, {"ubq-added.invalid", "192.0.2.30"}}, "ubq-removed.invalid"),
		{name: "manual-testing.boot", content: bytes.Clone(management)},
	}, nil
}
