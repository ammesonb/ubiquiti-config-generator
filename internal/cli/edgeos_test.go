package cli

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func TestDeployVerifiesAccessWithoutRequiringTestMappings(t *testing.T) {
	address, key, hosts, state := edgeOSTestServer(t, false)
	file := filepath.Join(t.TempDir(), "router.boot")
	if err := os.WriteFile(file, []byte("system { host-name router }"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var output bytes.Buffer
	code := Run(ctx, []string{"deploy", file, "--device", "edgeos", "--host", address, "--user", "test", "--identity", key, "--known-hosts", hosts}, Streams{Input: strings.NewReader("yes\n"), Output: &output, Error: &output, Interactive: true})
	state.mu.Lock()
	defer state.mu.Unlock()
	if code != 0 || state.logins != 2 || state.verifications != 1 || state.confirms != 1 {
		t.Fatalf("code=%d logins=%d reads=%d confirms=%d output=%s", code, state.logins, state.verifications, state.confirms, output.String())
	}
}

// Exercise the production CLI and SSH transport against controlled firmware responses.
func TestEdgeOSTestCommand(t *testing.T) {
	for _, failLoad := range []bool{false, true} {
		t.Run(map[bool]string{false: "A_and_B", true: "load_failure"}[failLoad], func(t *testing.T) {
			address, key, hosts, state := edgeOSTestServer(t, failLoad)
			management := filepath.Join(t.TempDir(), "access.boot")
			if err := os.WriteFile(management, []byte("system {\n    host-name baseline\n}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			var output bytes.Buffer
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			code := Run(ctx, []string{"--test", "--device", "edgeos", "--host", address, "--user", "test", "--identity", key, "--known-hosts", hosts, "--base-file", management}, Streams{Input: strings.NewReader("yes\nyes\n"), Output: &output, Error: &output, Interactive: true})
			state.mu.Lock()
			defer state.mu.Unlock()
			if failLoad {
				if code != 1 || state.commits != 0 || state.confirms != 0 || !strings.Contains(output.String(), "deployment load failed") {
					t.Fatalf("code=%d commits=%d confirms=%d output=%s", code, state.commits, state.confirms, output.String())
				}
			} else if code != 0 || state.commits != 2 || state.confirms != 2 || state.verifications != 2 || state.uploads != 2 || state.saves != 0 {
				t.Fatalf("code=%d commits=%d confirms=%d verifies=%d uploads=%d saves=%d output=%s", code, state.commits, state.confirms, state.verifications, state.uploads, state.saves, output.String())
			}
		})
	}
}

func TestCommitTimeoutDiagnostics(t *testing.T) {
	for _, debug := range []bool{false, true} {
		address, key, hosts, state := edgeOSTestServer(t, false)
		state.mu.Lock()
		state.stallCommit = true
		state.mu.Unlock()
		file := filepath.Join(t.TempDir(), "access.boot")
		if err := os.WriteFile(file, []byte("system { host-name baseline }"), 0o600); err != nil {
			t.Fatal(err)
		}
		args := []string{"--test", "--base-file", file, "--device", "edgeos", "--host", address, "--user", "test", "--identity", key, "--known-hosts", hosts, "--command-timeout", "500ms"}
		if debug {
			args = append(args, "--debug")
		}
		var output, diagnostics bytes.Buffer
		code := Run(t.Context(), args, Streams{Input: strings.NewReader("yes\n"), Output: &output, Error: &diagnostics, Interactive: true})
		got := diagnostics.String()
		if code != 1 || !strings.Contains(got, "waiting for commit-confirm") || !strings.Contains(got, "context deadline exceeded") {
			t.Fatalf("unexpected diagnostics: %s", got)
		}
		for _, want := range []string{"private prompt", "private diagnostic", "may contain credentials", `\x1b`} {
			if strings.Contains(got, want) != debug || strings.Contains(output.String(), want) || strings.Contains(got, "\x1b") {
				t.Fatalf("unexpected debug output: %s", got)
			}
		}
	}
}

type edgeOSTestState struct {
	stallCommit                                      bool
	mu                                               sync.Mutex
	active                                           string
	pending                                          bool
	logins                                           int
	commits, confirms, verifications, uploads, saves int
}

func edgeOSTestServer(t *testing.T, failLoad bool) (string, string, string, *edgeOSTestState) {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
		if !bytes.Equal(key.Marshal(), signer.PublicKey().Marshal()) {
			return nil, errors.New("wrong identity")
		}
		return nil, nil
	}}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	keyPath := filepath.Join(directory, "key")
	hostsPath := filepath.Join(directory, "known_hosts")
	block, err := ssh.MarshalPrivateKey(private, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hostsPath, []byte(knownhosts.Line([]string{listener.Addr().String()}, signer.PublicKey())+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	state := &edgeOSTestState{}
	var connectionsMu sync.Mutex
	var connections []net.Conn
	var workers sync.WaitGroup
	acceptDone := make(chan struct{})
	go func() {
		defer close(acceptDone)
		for {
			raw, err := listener.Accept()
			if err != nil {
				return
			}
			connectionsMu.Lock()
			connections = append(connections, raw)
			connectionsMu.Unlock()
			workers.Add(1)
			go func() {
				defer workers.Done()
				defer func() { _ = raw.Close() }()
				connection, channels, requests, err := ssh.NewServerConn(raw, config)
				if err != nil {
					return
				}
				defer func() { _ = connection.Close() }()
				state.mu.Lock()
				state.logins++
				state.mu.Unlock()
				go ssh.DiscardRequests(requests)
				var handlers sync.WaitGroup
				var candidate string
				var loaded bool
				for incoming := range channels {
					channel, requests, err := incoming.Accept()
					if err != nil {
						break
					}
					handlers.Add(1)
					go func() {
						defer handlers.Done()
						defer func() { _ = channel.Close() }()
						var terminal bool
						for request := range requests {
							if request.Type == "pty-req" {
								terminal = true
								_ = request.Reply(true, nil)
								continue
							}
							if request.Type != "exec" {
								_ = request.Reply(false, nil)
								continue
							}
							var payload struct{ Command string }
							if err := ssh.Unmarshal(request.Payload, &payload); err != nil {
								return
							}
							_ = request.Reply(true, nil)
							if terminal != strings.Contains(payload.Command, "\ncommit-confirm ") {
								t.Error("expected a PTY only for EdgeOS commit-confirm")
								return
							}
							if strings.HasPrefix(payload.Command, "/bin/vbash -c") {
								_, _ = io.WriteString(channel, "UBQ_READY:123\n")
								_, _ = io.Copy(io.Discard, channel)
								_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
								return
							}
							input, err := io.ReadAll(channel)
							if err != nil {
								return
							}
							script := string(input)
							if terminal {
								if len(input) != 0 || !strings.HasPrefix(payload.Command, "/bin/bash -c ") {
									t.Error("expected the commit script in the exec request")
									return
								}
								script = payload.Command
							}
							status := uint32(0)
							var output string
							state.mu.Lock()
							switch {
							case strings.HasPrefix(payload.Command, "umask 077; cat >"):
								state.uploads++
								if strings.Contains(script, "ubq-") && !strings.Contains(script, "host-name baseline") {
									status = 1
								} else if strings.Contains(script, "ubq-removed.invalid") {
									candidate = "A"
								} else if strings.Contains(script, "ubq-added.invalid") {
									candidate = "B"
								} else if strings.Contains(script, "host-name router") {
									candidate = "ordinary"
								}
							case strings.Contains(payload.Command, "show configuration commands"):
								state.verifications++
								switch state.active {
								case "ordinary":
									output = "set system host-name router\n"
								case "A":
									output = "set system static-host-mapping host-name ubq-retained.invalid inet '192.0.2.10'\nset system static-host-mapping host-name ubq-removed.invalid inet '192.0.2.20'\n"
								case "B":
									output = "set system static-host-mapping host-name ubq-retained.invalid inet '192.0.2.11'\nset system static-host-mapping host-name ubq-added.invalid inet '192.0.2.30'\n"
								}
							case strings.Contains(script, "type commit-confirm"):
								output = "device warning\nUBQ_PREFLIGHT:passed\nmore output\n"
							case strings.Contains(script, "grep -E 'Warning:"):
								output = "/* === vyatta-config-version: \"system@1\" === */\n"
							case strings.Contains(script, "\nload '"):
								loaded = true
								if failLoad {
									status = 1
								}
							case strings.Contains(script, "\ncommit-confirm "):
								if state.stallCommit {
									state.mu.Unlock()
									_, _ = io.WriteString(channel, "UBQ_COMMIT:session_ready\r\nUBQ_COMMIT:rollback_clear\r\nprivate prompt\x1b[2J")
									_, _ = io.WriteString(channel.Stderr(), "private diagnostic")
									for req := range requests {
										_ = req.Reply(false, nil)
									}
									return
								}
								if !terminal || !loaded || candidate == "" {
									status = 1
								} else {
									state.commits++
									state.active = candidate
									state.pending = true
									output = "UBQ_COMMIT:session_ready\r\nUBQ_COMMIT:rollback_clear\r\nProceed? [yes]\r\nUBQ_COMMIT:command_returned\r\nUBQ_COMMIT:candidate_applied\r\nUBQ_COMMIT:rollback_verified\r\nUBQ_ROLLBACK_JOB:42\r\n"
								}
							case strings.Contains(script, "\nconfirm >/dev/null"):
								state.confirms++
								state.pending = false
							case strings.Contains(script, "vyatta-save-config.pl"):
								state.saves++
							case strings.Contains(script, "job=$(sudo -n cat"):
								if state.pending {
									output = "42"
								}
							case strings.Contains(script, "teardownSession"):
							default:
								status = 1
							}
							state.mu.Unlock()
							_, _ = io.WriteString(channel, output)
							_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
							return
						}
					}()
				}
				handlers.Wait()
			}()
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		<-acceptDone
		connectionsMu.Lock()
		for _, connection := range connections {
			_ = connection.Close()
		}
		connectionsMu.Unlock()
		workers.Wait()
	})
	return listener.Addr().String(), keyPath, hostsPath, state
}
