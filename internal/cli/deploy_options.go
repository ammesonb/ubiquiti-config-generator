package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ammesonb/ubiquiti-config-generator/internal/deployment"
	"github.com/ammesonb/ubiquiti-config-generator/internal/sshclient"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

type deployOptions struct {
	File, MergeFile, Host, User, Identity, KnownHosts string
	ConfirmTimeout, ConnectTimeout, CommandTimeout    time.Duration
	HostKeyAlgorithms                                 string
	Save                                              bool
	Device                                            string
	SSHAgent                                          bool
	AgentSocket                                       string
	Test                                              bool
}

func parseDeployOptions(args []string, output io.Writer) (deployOptions, error) {
	flags := flag.NewFlagSet("deploy", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Usage = func() {
		flags.SetOutput(output)
		flags.PrintDefaults()
	}
	host := flags.String("host", "", "required: device SSH address (host:port)")
	user := flags.String("user", "", "required: SSH username")
	identity := flags.String("identity", "", "private key file, or public key selector with --ssh-agent")
	device := flags.String("device", "vyos", "device type: vyos or edgeos")
	sshAgent := flags.Bool("ssh-agent", false, "authenticate through the SSH agent (supports hardware-backed keys)")
	agentSocket := flags.String("agent-socket", "", "SSH agent socket or Windows pipe; implies --ssh-agent")
	test := flags.Bool("test", false, "generate and deploy A/B test configurations, merging --merge-file each time")
	hosts := flags.String("known-hosts", "", "required: trusted SSH host keys file")
	timeout := flags.Duration("confirm-timeout", 5*time.Minute, "verification window (whole minutes)")
	connect := flags.Duration("connect-timeout", 30*time.Second, "SSH connection timeout")
	command := flags.Duration("command-timeout", 30*time.Second, "device operation timeout")
	algorithms := flags.String("host-key-algorithms", "", "comma-separated SSH host key algorithms (match the trusted device key)")
	mergeFile := flags.String("merge-file", "", "configuration fragment to merge after loading the replacement file")
	save := flags.Bool("save", false, "persist configuration after acceptance")
	rest := args
	var file string
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		file = rest[0]
		rest = rest[1:]
	}
	if err := flags.Parse(rest); err != nil {
		return deployOptions{}, err
	}
	if file == "" && flags.NArg() == 1 {
		file = flags.Arg(0)
	} else if flags.NArg() != 0 {
		return deployOptions{}, errors.New("provide exactly one configuration file")
	}
	options := deployOptions{
		File: file, MergeFile: *mergeFile, Host: *host, User: *user, Identity: *identity, KnownHosts: *hosts,
		ConfirmTimeout: *timeout, ConnectTimeout: *connect, CommandTimeout: *command,
		HostKeyAlgorithms: *algorithms, Save: *save, Device: *device, SSHAgent: *sshAgent || *agentSocket != "", AgentSocket: *agentSocket, Test: *test,
	}
	return options, options.validate()
}

func (o deployOptions) validate() error {
	var issues []error
	for _, field := range []struct{ name, value string }{
		{"--host", o.Host}, {"--user", o.User},
		{"--known-hosts", o.KnownHosts},
	} {
		if strings.TrimSpace(field.value) == "" {
			issues = append(issues, fmt.Errorf("%s is required", field.name))
		}
	}
	if !o.Test && strings.TrimSpace(o.File) == "" {
		issues = append(issues, errors.New("configuration file is required"))
	}
	if !o.SSHAgent && strings.TrimSpace(o.Identity) == "" {
		issues = append(issues, errors.New("--identity is required without --ssh-agent"))
	}
	if o.Device != "" && o.Device != "vyos" && o.Device != "edgeos" {
		issues = append(issues, errors.New("--device must be vyos or edgeos"))
	}
	if o.Test {
		if o.File != "" {
			issues = append(issues, errors.New("--test generates its configurations and does not accept a configuration file"))
		}
		if o.MergeFile == "" {
			issues = append(issues, errors.New("--test requires --merge-file"))
		}
		if o.Save {
			issues = append(issues, errors.New("--test does not save over the recovery configuration"))
		}
	}
	if strings.TrimSpace(o.Host) != "" {
		hostname, port, err := net.SplitHostPort(o.Host)
		switch {
		case err != nil:
			issues = append(issues, errors.New("--host must use host:port (enclose IPv6 addresses in brackets)"))
		case strings.TrimSpace(hostname) == "":
			issues = append(issues, errors.New("--host must include a hostname or IP address before the port"))
		default:
			if strings.ContainsAny(hostname, " \t\r\n") {
				issues = append(issues, errors.New("--host hostname or IP address must not contain whitespace"))
			}
			portNumber, err := strconv.Atoi(port)
			if err != nil || portNumber < 1 || portNumber > 65535 {
				issues = append(issues, errors.New("--host port must be an integer between 1 and 65535"))
			}
		}
	}
	for _, field := range []struct {
		name  string
		value time.Duration
	}{
		{"--confirm-timeout", o.ConfirmTimeout}, {"--connect-timeout", o.ConnectTimeout}, {"--command-timeout", o.CommandTimeout},
	} {
		if field.value <= 0 {
			issues = append(issues, fmt.Errorf("%s must be greater than zero", field.name))
		}
	}
	if o.ConfirmTimeout > 0 && o.ConfirmTimeout%time.Minute != 0 {
		issues = append(issues, errors.New("--confirm-timeout must be a whole number of minutes (for example, 5m)"))
	}
	if o.HostKeyAlgorithms != "" {
		supported := ssh.SupportedAlgorithms().HostKeys
		for _, algorithm := range strings.Split(o.HostKeyAlgorithms, ",") {
			algorithm = strings.TrimSpace(algorithm)
			if !slices.Contains(supported, algorithm) {
				issues = append(issues, fmt.Errorf("--host-key-algorithms: %q is unsupported; choose from %s", algorithm, strings.Join(supported, ", ")))
			}
		}
	}
	return errors.Join(issues...)
}

func loadDeployment(options deployOptions) (deployment.Request, sshclient.Config, error) {
	var content []byte
	var err error
	if !options.Test {
		content, err = os.ReadFile(options.File)
		if err != nil {
			return deployment.Request{}, sshclient.Config{}, fmt.Errorf("configuration file: %w", err)
		}
		if len(content) == 0 {
			return deployment.Request{}, sshclient.Config{}, errors.New("configuration file is empty")
		}
	}
	var auth []ssh.AuthMethod
	var agentPublicKey []byte
	agentSocket := options.AgentSocket
	if options.SSHAgent {
		if agentSocket == "" {
			agentSocket = sshclient.DefaultAgentSocket()
		}
		if agentSocket == "" {
			return deployment.Request{}, sshclient.Config{}, errors.New("--ssh-agent requires SSH_AUTH_SOCK or --agent-socket")
		}
		if options.Identity != "" {
			key, err := os.ReadFile(options.Identity)
			if err != nil {
				return deployment.Request{}, sshclient.Config{}, fmt.Errorf("--identity: %w", err)
			}
			public, _, _, _, err := ssh.ParseAuthorizedKey(key)
			if err != nil {
				return deployment.Request{}, sshclient.Config{}, errors.New("--identity must be an SSH public key when using --ssh-agent")
			}
			agentPublicKey = public.Marshal()
		}
	} else {
		key, err := os.ReadFile(options.Identity)
		if err != nil {
			return deployment.Request{}, sshclient.Config{}, fmt.Errorf("--identity: %w", err)
		}
		signer, err := ssh.ParsePrivateKey(key)
		if err != nil {
			var encrypted *ssh.PassphraseMissingError
			if errors.As(err, &encrypted) {
				return deployment.Request{}, sshclient.Config{}, errors.New("--identity is encrypted; use --ssh-agent for passphrase-protected keys")
			}
			return deployment.Request{}, sshclient.Config{}, errors.New("--identity does not contain a supported SSH private key")
		}
		auth = []ssh.AuthMethod{ssh.PublicKeys(signer)}
	}
	hostKey, err := knownhosts.New(options.KnownHosts)
	if err != nil {
		var fileError *os.PathError
		if errors.As(err, &fileError) {
			return deployment.Request{}, sshclient.Config{}, fmt.Errorf("--known-hosts: %w", fileError)
		}
		// Parser errors can include file contents, so only expose the format failure.
		return deployment.Request{}, sshclient.Config{}, errors.New("--known-hosts contains an invalid host key entry")
	}
	var hostKeyAlgorithms []string
	if options.HostKeyAlgorithms != "" {
		for _, algorithm := range strings.Split(options.HostKeyAlgorithms, ",") {
			algorithm = strings.TrimSpace(algorithm)
			hostKeyAlgorithms = append(hostKeyAlgorithms, algorithm)
		}
	}
	request := deployment.Request{
		Artifact: deployment.Artifact{Content: content}, ConfirmTimeout: options.ConfirmTimeout, SaveAfterConfirm: options.Save,
	}
	if options.MergeFile != "" {
		content, err := os.ReadFile(options.MergeFile)
		if err != nil {
			return deployment.Request{}, sshclient.Config{}, fmt.Errorf("--merge-file: %w", err)
		}
		if len(content) == 0 {
			return deployment.Request{}, sshclient.Config{}, errors.New("--merge-file is empty")
		}
		request.MergeArtifact = &deployment.Artifact{Content: content}
	}
	sshConfig := sshclient.Config{
		Address: options.Host, User: options.User, Auth: auth, AgentSocket: agentSocket, AgentPublicKey: agentPublicKey,
		HostKey: hostKey, HostKeyAlgorithms: hostKeyAlgorithms,
		ConnectTimeout: options.ConnectTimeout, CommandTimeout: options.CommandTimeout,
	}
	return request, sshConfig, nil
}
