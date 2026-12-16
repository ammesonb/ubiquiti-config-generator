package cli

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ammesonb/ubiquiti-config-generator/internal/logging"
)

func generateTestFiles(args []string, streams Streams) int {
	flags := flag.NewFlagSet("--generate-test-files", flag.ContinueOnError)
	flags.SetOutput(streams.Error)
	baseFile := flags.String("base-file", "", "required: local configuration to use for both test files")
	directory := flags.String("output-dir", "", "required: new directory for generated test files")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *baseFile == "" || *directory == "" || flags.NArg() != 0 {
		_, _ = fmt.Fprintln(streams.Error, "--generate-test-files requires --base-file and --output-dir, with no positional arguments")
		return 2
	}
	files, err := readTestFiles(*baseFile)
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
	_ = log.Info("Generated two complete configurations containing the base settings.")
	return 0
}

type testFile struct {
	name     string
	content  []byte
	mappings [][2]string
	absent   string
}

// Locate the opening brace without reserializing credentials, comments or firmware metadata.
func mappingInsertionPoint(base []byte) (offset int, existing bool, err error) {
	depth := 0
	inSystem := false
	var header string
	invalid := errors.New("malformed or unsupported configuration structure")
	for i := 0; i < len(base); i++ {
		switch base[i] {
		case ' ', '\t', '\r':
			continue
		case '\n':
			header = ""
		case '/':
			if bytes.HasPrefix(base[i:], []byte("//")) {
				end := bytes.IndexByte(base[i:], '\n')
				if end < 0 {
					i = len(base)
				} else {
					i += end
				}
				header = ""
			} else if bytes.HasPrefix(base[i:], []byte("/*")) {
				end := bytes.Index(base[i+2:], []byte("*/"))
				if end < 0 {
					return 0, false, invalid
				}
				i += end + 3
			} else {
				header = "other"
			}
		case '"':
			header = "other"
			i++
			for i < len(base) && base[i] != '"' {
				if base[i] == '\\' {
					i++
				}
				i++
			}
			if i >= len(base) {
				return 0, false, invalid
			}
		case '{':
			if header == "" {
				return 0, false, invalid
			}
			if depth == 0 && header == "system" {
				if offset != 0 {
					return 0, false, errors.New("multiple system blocks")
				}
				inSystem, offset = true, i+1
			} else if inSystem && depth == 1 && header == "static-host-mapping" {
				if existing {
					return 0, false, errors.New("multiple system static-host-mapping blocks")
				}
				existing, offset = true, i+1
			}
			depth++
			header = ""
		case '}':
			depth--
			if depth < 0 {
				return 0, false, invalid
			}
			if depth == 0 {
				inSystem = false
			}
			header = ""
		default:
			start := i
			for i+1 < len(base) && !strings.ContainsRune(" \t\r\n{}\"/", rune(base[i+1])) {
				i++
			}
			if header == "" {
				header = string(base[start : i+1])
			} else {
				header = "other"
			}
		}
	}
	if depth != 0 {
		return 0, false, invalid
	}
	if offset == 0 {
		return 0, false, errors.New("expected a top-level system block")
	}
	if bytes.HasPrefix(base[offset:], []byte("\r\n")) {
		offset += 2
	} else if offset < len(base) && base[offset] == '\n' {
		offset++
	}
	return offset, existing, nil
}

func readTestFiles(path string) ([]testFile, error) {
	base, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("--base-file: %w", err)
	}
	return manualTestFiles(base)
}

func manualTestFiles(base []byte) ([]testFile, error) {
	if len(bytes.TrimSpace(base)) == 0 {
		return nil, errors.New("--base-file is empty")
	}
	lower := bytes.ToLower(base)
	for _, name := range []string{"ubq-retained.invalid", "ubq-removed.invalid", "ubq-added.invalid"} {
		if bytes.Contains(lower, []byte(name)) {
			return nil, fmt.Errorf("--base-file already contains reserved test hostname %s", name)
		}
	}
	offset, existing, err := mappingInsertionPoint(base)
	if err != nil {
		return nil, fmt.Errorf("--base-file: %w", err)
	}
	newline := "\n"
	if bytes.Contains(base, []byte("\r\n")) {
		newline = "\r\n"
	}
	render := func(name string, entries [][2]string, absent string) testFile {
		var block strings.Builder
		if !existing {
			block.WriteString("    static-host-mapping {\n")
		}
		for _, entry := range entries {
			fmt.Fprintf(&block, "        host-name %s {\n            inet %s\n        }\n", entry[0], entry[1])
		}
		if !existing {
			block.WriteString("    }\n")
		}
		insert := strings.ReplaceAll(block.String(), "\n", newline)
		if base[offset-1] != '\n' {
			insert = newline + insert
		}
		content := bytes.Join([][]byte{base[:offset], []byte(insert), base[offset:]}, nil)
		return testFile{name: name, content: content, mappings: entries, absent: absent}
	}
	return []testFile{
		render("test-a.boot", [][2]string{{"ubq-retained.invalid", "192.0.2.10"}, {"ubq-removed.invalid", "192.0.2.20"}}, "ubq-added.invalid"),
		render("test-b.boot", [][2]string{{"ubq-retained.invalid", "192.0.2.11"}, {"ubq-added.invalid", "192.0.2.30"}}, "ubq-removed.invalid"),
	}, nil
}
