# ubiquiti-config-generator
<p align="center">
  <a href="https://travis-ci.com/ammesonb/ubiquiti-config-generator"><img alt="Build Status" src="https://travis-ci.com/ammesonb/ubiquiti-config-generator.svg?branch=main"></a>
  <a href="https://codecov.io/gh/ammesonb/ubiquiti-config-generator">
    <img src="https://codecov.io/gh/ammesonb/ubiquiti-config-generator/branch/main/graph/badge.svg" />
  </a>
  <a href="https://pyup.io/repos/github/ammesonb/ubiquiti-config-generator/"><img src="https://pyup.io/repos/github/ammesonb/ubiquiti-config-generator/shield.svg" alt="Updates" /></a>
  <a href="https://github.com/psf/black"><img alt="Code style: black" src="https://img.shields.io/badge/code%20style-black-000000.svg"></a>
  <a href="https://github.com/ammesonb/ubiquiti-config-generator/blob/trunk/LICENSE"><img alt="License: MIT" src="https://img.shields.io/badge/License-MIT-purple.svg"></a>
</p>

## Go development

The existing Python implementation, examples, tests, and tooling remain available in this repository.
A new Go implementation is being developed alongside them under `cmd/ubiquiti-config-generator/`.
The Go command deploys a complete configuration file to a device, with a timed rollback unless you explicitly accept the changes.

Install Go 1.27.1, GNU Make, and golangci-lint v2.13.2.
See [development setup](docs/development.md) for installation and command details.

```text
make fmt
make check
make run
```

`make check` builds the Go command, runs static checks including formatting, and checks module metadata without rewriting source files.
It runs the ordinary Go tests, but does not run router smoke tests or the legacy Python tests.
Build output goes to the ignored `bin/` directory.

### Deploy a configuration file

Run the command from an interactive terminal with SSH authentication and a known-hosts file that trusts the device.
Use `--device TYPE` to select the device type (`vyos` or `edgeos`, default `vyos`):

```text
bin/ubiquiti-config-generator deploy router.boot --device TYPE --host HOST:PORT --user USER --identity /path/to/key --known-hosts /path/to/known_hosts --confirm-timeout 5m --save
```

The file replaces the complete configuration, so settings omitted from it are removed.
Avoid other configuration changes on the same device until you have accepted the deployment or verified rollback.
Without `--ssh-agent`, the identity file must contain an unencrypted private key.
Use `--ssh-agent` for an agent-backed identity, including hardware security keys; optional `--identity` then selects a public key from the agent.
The confirmation window must be a positive whole number of minutes.
Once the command prompts you, check connectivity and the intended settings on the device, then enter `yes` to accept them.
Acceptance disables automatic rollback, and `--save` also persists the configuration across restart.
Without `--save`, accepted changes remain active but are not saved by this command.

Leaving the prompt unanswered or declining leaves the device's rollback timer enabled.
The command stops waiting shortly before the requested window ends, or when polling finds that confirmation is no longer pending.
A disconnected device or an ended confirmation window does not establish whether rollback completed, so inspect device state before retrying.
If the device offers multiple SSH host keys, use `--host-key-algorithms` to select algorithms matching the keys trusted in your known-hosts file.
Use `deploy --help` for connection and operation timeout options.

Use `--generate-test-files --base-file FILE --output-dir NEW_DIRECTORY` to inspect two complete test configurations locally.
Both files include the base configuration and its credentials, so keep them private.
To deploy the pair, use `--test --base-file FILE` with the device and SSH options above.
Each deployment replaces the running configuration, so the base file must include everything needed to retain access.
Test mode checks the host mapping changes and asks for confirmation after each deployment.
It leaves accepted changes running without saving them across a restart.

See the [documentation index](docs/README.md), [feature articles](docs/features/README.md), [roadmap](docs/roadmap.md), and [planned testing strategy](docs/testing.md) for the Go implementation.
The product remains a GitHub App installed on separate repositories that hold actual device settings and configuration files.

## Python implementation reference

The following documentation describes the existing Python implementation and its configuration format.
The Go implementation's intended behavior and progress are documented separately above.

This application will dynamically generate and deploy configuration changes for Ubiquiti routers based on local configuration abstractions.
Its focus is on host-centric home networks, with VLAN network segmentation and strict firewalls blocking access to/from networks.
As such, complex _network_ configurations, such as shared subnets across interfaces, is not something it is currently set up for.

That said, it is intended to reduce human error to a minimum, with validations being run automatically to flag errors such as host addresses not being in the designated subnets, multiple hosts assigned the same IP, and more (see below for a complete list).
It will also automatically figure out firewall mappings based on your inputs, port forwards, NAT translations, and more.

NOTE: configurations are NOT applied comprehensively; only changes will be applied to minimize risk of catastrophically damaging your router.
That means you still can manually enter anything you would like, BUT it will not have the collision/safety detection this application aims to provide.

----

### Data Schema
This [diagram.net](https://app.diagrams.net/?src=about#G1Lw4wh8zmSl0JGgrkhEczMQtAOhgKbUKq) shows the data architecture in use.
**It may be helpful to reference the sample router config included on this repo, which is also used for automated testing.**

First, there are a few auxiliary schemas to call out up front:
- Some various global settings can be set in the global.yaml file as you see fit - none are required.
    - Use `/` to denote arbitrarily-nested configuration paths in the yaml keys
- Port groups are mapped separately, since they are by definition shared amongst multiple hosts and cannot easily be dynamically created via the paradigm in use.
- External addresses is a list of any outside IP addresses, accessible from the world
    - These are used in case of hairpin NAT, where you need to redirect a request to an external domain back inside your network
- NAT is defined globally, with any rules for masquerade etc. defined explicitly in the nat/#.yaml files

The bulk of the configuration follows.
- A network is the parent node, which defines a subnet and interface (and any other dhcp server options).
    - Currently only ONE subnet per network is supported, but it should be fairly trivial to extend the YAML to allow for subnets to be a list
    - Also limits DHCP ranges to ONE per network, e.g. 200-254, NOT 100-150 + 200-250
    - Interface details are rolled up to be include in the network, including VIF
- Firewalls belong to the network, and have directions, default actions, and how of a gap to leave when creating rule numbers (e.g. 10, 20, 30, ...).
    - Firewall rules will be automatically created based on host configurations, but can be explicitly defined as well
    - Auto-incrementing numbering will skip any which are defined manually
- A host belongs to a network (not an interface, since interfaces _also_ map to networks), and has many of the properties you would expect for the address/firewall mappings you would expect.
    - Hosts are more complex, so will be better-documented in the next section

### Hosts
The host is the a principal item in this configuration.

You must:
- For dynamic firewall configuration, specify either an address group and/or IP address belonging to the host
- Provide numeric ports, or names of valid port groups

You can:
- Provide ports to forward (NAT)
- Provide ports to redirect via hairpin (back to local network instead of exiting the router through WAN, NAT)
- Specify addresses/ports to allow inbound requests to/for (firewall)
    - These should be lists of address/port combinations

### Automatic validations
The automatic checks for configuration consistency are as follows:
- Since file names have to be unique, you cannot have two of the same network, interface, firewall, etc
- Address and port group names must actually exist to be used
- Reduction of human error in typing, since only one instance of any given data point
    - Device name or address, port (group) definitions, etc
- The same address cannot be used by multiple hosts
- The same address range cannot be shared across networks
- Firewall rules cannot be merged - e.g. rule 80 and 90 can't be mixed together by accident
    - Unless you manually change it in your configuration
- enable/disable keywords can be checked before commit/save called

### Committing changes
When you commit your changes to the repo, the post-merge hook will execute using the details in `router_connection_config.yaml`.
The hook will create commands using your diff, and apply them.
Unless you have specified the `autosave` configuration flag, it will NOT save the changes to disk, allowing for a reboot should something unexpected occur.
Otherwise, you will run `save` yourself after verifying the changes worked as expected.

### Getting started
#### Configuring this repository
First, fork or clone this repository.
You will likely want to move this to a self-hosted or at the very least private repository as it will contain references to your router configuration and details about connecting to your router.
Fully fill out the deploy configuration in `deploy.yaml`, as it contains necessary details for connecting to your router and deploy configurations, such as auto-restart times if you do not confirm changes!

Next, we will set up your router configurations.

#### Router configuration
As mentioned above, see `sample_router_config` for a working example.
These files MUST be stored in a separate repository, which can be cloned independently of this codebase.

The file structure is as follows:
1. Put any (if applicable) external addresses in `external_addresses.yaml`
2. Fill out any configurations you wish to set in the rest of the top-level files
    1. Port groups, global settings, NAT
3. For each network:
    1. Add a new folder under `networks` with the desired network name
    2. Create a `config.yaml` file
        1. The contents will be key-value pairs that should map to Ubiquiti key names
        2. There is validation of those key names, but it may not be complete
    3. Optionally, add a `firewalls` folder for each of the `in`/`out`/`local`, as desired
        1. For each, add a folder with the firewall's name, and a `config.yaml` file under it
        2. If any omitted, placeholders will be created with a generic default of `accept`, since required for hosts to (potentially) add firewall rules to it
    4. Create a `hosts` folder (if there will be hosts statically mapped to this network)

#### Setting up GitHub integrations
##### The GitHub App
1. Go to the [new app page](https://github.com/settings/apps/new).
2. Add a title and/or description that makes sense to you
3. Ensure a webhook URL is present, and active is ticked
    1. Provide a secret (recommended)
    2. TODO: which files need to be present at the webhook URL, at what addresses?
4. Set **repository** permissions to the following (TODO: is this exhaustive?)
    1. Checks: read/write
        1. To ensure that configuration is valid, automatically, for PRs
    2. Contents: read
        1. In order to pull configurations from GitHub, and deploy them
    3. Deployments: read/write
        1. To report status of deploying configurations
    4. Pull requests: read/write
        1. To add details to PRs about commands that would run, configuration state, etc.
    5. Commit statuses: read/write
        1. To report state of a given commit on the primary branch
5. Set event subscriptions to the following (TODO: is this exhaustive?)
    1. Check run
        1. To perform checks on the configuration
    2. Check suite
        1. To schedule checks on the configuration
    3. Deployment (TODO: and/or status?)
        1. To interact with the deployment status
    4. Pull request (TODO: is this needed?)
        1. MAYBE for checks or something? Push may be the better thing here
    5. Push
        1. To know when to schedule check runs or deployments
6. Ensure "only this account" is ticked for where the app can be installed
7. Create the application
8. Optionally, follow [this guide](https://docs.github.com/en/free-pro-team@latest/github/administering-a-repository/enabling-required-status-checks) to require status checks.
    1. This _may_ require Pro version of GitHub (or a public config repo), either of which may be undesirable
    2. This is not required, but obviously would offer stronger protections against accidentally merging a broken configuration
9. Create a private configuration repo, if you have do not have one for your configuration already
10. Install the GitHub app to that repository

##### Configuring the app
1. Note the app ID, and add it in the deploy.yaml file
2. Go to the app's settings page, and generate a new private key.
  - This should be placed somewhere code in this repo can read it, and stored in the private-key-path property in deploy.yaml
3. Set the folders to clone configs into as desired - THEY MUST BE DIFFERENT LOCATIONS
4. Note the webhook port defaults to 54321 - this should be configured as desired, with a reverse proxy forwarded to that port
