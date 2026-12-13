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
)

func generateTestFiles(args []string, streams Streams) int {
	flags := flag.NewFlagSet("--test", flag.ContinueOnError)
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
		_, _ = fmt.Fprintln(streams.Error, "--test requires --merge-file and --output-dir, with no positional arguments")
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
	for _, file := range files {
		target := filepath.Join(*directory, file.name)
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
	_, _ = fmt.Fprintf(streams.Output, "Generated test-a.boot, test-b.boot, and manual-testing.boot in %s.\n", *directory)
	_, _ = fmt.Fprintln(streams.Output, "B changes ubq-retained.invalid, removes ubq-removed.invalid, and adds ubq-added.invalid.\nMerge manual-testing.boot after each test file is loaded and before committing.\nNo device was contacted. Generated files may contain credentials; keep them out of Git.")
	return 0
}

type testFile struct {
	name    string
	content []byte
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
	metadata := regexp.MustCompile(`(?s)/\*\s*=== vyatta-config-version:.*?\*/|// vyos-config-version:[^\r\n]*`).Find(management)
	render := func(entries [][2]string) []byte {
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
		return []byte(config.String())
	}
	return []testFile{
		{"test-a.boot", render([][2]string{{"ubq-retained.invalid", "192.0.2.10"}, {"ubq-removed.invalid", "192.0.2.20"}})},
		{"test-b.boot", render([][2]string{{"ubq-retained.invalid", "192.0.2.11"}, {"ubq-added.invalid", "192.0.2.30"}})},
		{"manual-testing.boot", bytes.Clone(management)},
	}, nil
}
