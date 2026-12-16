# trellis-cli

[![Build status]( https://img.shields.io/github/actions/workflow/status/roots/trellis-cli/ci.yml?branch=master&style=flat-square)](https://github.com/roots/trellis-cli/actions)
![GitHub release](https://img.shields.io/github/release/roots/trellis-cli?style=flat-square)
![GitHub downloads](https://img.shields.io/github/downloads/roots/trellis-cli/total?label=github%20downloads&style=flat-square)
[![Follow Roots](https://img.shields.io/badge/follow%20@rootswp-1da1f2?logo=twitter&logoColor=ffffff&message=&style=flat-square)](https://twitter.com/rootswp)
[![Sponsor Roots](https://img.shields.io/badge/sponsor%20roots-525ddc?logo=github&style=flat-square&logoColor=ffffff&message=)](https://github.com/sponsors/roots)

A command-line interface (CLI) to manage [Trellis](https://roots.io/trellis/) projects via the `trellis` command. It includes:
* Smart autocompletion (based on your defined environments and sites)
* Automatic Virtualenv integration for easier dependency management
* Easy [DigitalOcean](https://roots.io/r/digitalocean) droplet creation
* Better Ansible Vault support for encrypting files

## Support us

Roots is an independent open source org, supported only by developers like you. Your sponsorship funds [WP Packages](https://wp-packages.org/) and the entire Roots ecosystem, and keeps them independent. Support us by purchasing [Radicle](https://roots.io/radicle/) or [sponsoring us on GitHub](https://github.com/sponsors/roots) — sponsors get access to our private Discord.

### Sponsors

<a href="https://carrot.com/"><img src="https://cdn.roots.io/app/uploads/carrot.svg" alt="Carrot" height="90"></a> <a href="https://wordpress.com/"><img src="https://cdn.roots.io/app/uploads/wordpress.svg" alt="WordPress.com" height="90"></a> <a href="https://www.itineris.co.uk/"><img src="https://cdn.roots.io/app/uploads/itineris.svg" alt="Itineris" height="90"></a> <a href="https://kinsta.com/?kaid=OFDHAJIXUDIV"><img src="https://cdn.roots.io/app/uploads/kinsta.svg" alt="Kinsta" height="90"></a> <a href="https://ploi.io/"><img src="https://cdn.roots.io/app/uploads/ploi.svg" alt="Ploi" height="90"></a>

## Quick Install (macOS and Linux via Homebrew)

`brew install roots/tap/trellis-cli`

### Upgrading to latest stable install via Homebrew

```bash
brew update
brew upgrade trellis-cli
```

## Quick Install (Unstable - macOS and Linux via Homebrew)

```bash
# Cleanup previous versions (if installed)
brew uninstall roots/tap/trellis-cli

# Install
brew install --HEAD roots/tap/trellis-cli-dev

# Upgrade
brew upgrade --fetch-HEAD roots/tap/trellis-cli-dev
```

### Script

We also offer a quick script version:

```bash
# You might need sudo before bash
curl -sL https://roots.io/trellis/cli/get | bash

# Turns on debug logging
curl -sL https://roots.io/trellis/cli/get | bash -s -- -d

# Sets bindir or installation directory, Defaults to '/usr/local/bin'
curl -sL https://roots.io/trellis/cli/get | bash -s -- -b /path/to/my/bin
```

## Manual Install

trellis-cli provides binary releases for a variety of OSes. These binary versions can be manually downloaded and installed.

1. Download the [latest release](https://github.com/roots/trellis-cli/releases/latest) or any [specific version](https://github.com/roots/trellis-cli/releases)
2. Unpack it (`tar -zxvf trellis_1.0.0_Linux_x86_64.tar.gz`)
3. Find the `trellis` binary in the unpacked directory, and move it to its desired destination (`mv trellis_1.0.0_Darwin_x86_64/trellis /usr/local/bin/trellis`)
4. Make sure the above path is in your `$PATH`

<details>
<summary>Windows / WSL Install</summary>

> **Warning**: trellis-cli does not currently support Windows or WSL.

For Windows and WSL support, see the community-maintained fork at [qwatts-dev/trellis-cli](https://github.com/qwatts-dev/trellis-cli).

</details>

## Verify Attestation
trellis-cli artifacts can be [cryptographically verified via GitHub CLI](https://docs.github.com/en/actions/security-for-github-actions/using-artifact-attestations/using-artifact-attestations-to-establish-provenance-for-builds#verifying-artifact-attestations-with-the-github-cli).

```console
$ gh attestation verify --repo roots/trellis-cli /path/to/trellis_Darwin_arm64.tar.gz

Loaded digest sha256:xxxxxxx for file://path/to/trellis_Darwin_arm64.tar.gz
Loaded 1 attestation from GitHub API

The following policy criteria will be enforced:
- Predicate type must match:................ https://slsa.dev/provenance/v1
- Source Repository Owner URI must match:... https://github.com/roots
- Source Repository URI must match:......... https://github.com/roots/trellis-cli
- Subject Alternative Name must match regex: (?i)^https://github.com/roots/trellis-cli/
- OIDC Issuer must match:................... https://token.actions.githubusercontent.com

✓ Verification succeeded!

The following 1 attestation matched the policy criteria

- Attestation #1
  - Build repo:..... roots/trellis-cli
  - Build workflow:. .github/workflows/release.yml@refs/tags/v0.0.1
  - Signer repo:.... roots/trellis-cli
  - Signer workflow: .github/workflows/release.yml@refs/tags/v0.0.1
```

## Shell Integration

### Autocompletes

Homebrew installs trellis-cli's shell completion automatically by default. If shell completions aren't working, or you installed manually not using Homebrew, you'll need to install the completions manually.

To use the trellis-cli's autocomplete via Homebrew's shell completion:

1. Follow Homebrew's install instructions https://docs.brew.sh/Shell-Completion

    Note: For zsh, as the instructions mention, be sure compinit is autoloaded and called, either explicitly or via a framework like oh-my-zsh.

2. Then run:

    ```bash
    brew reinstall trellis-cli
    ```

To install shell completions manually, run the following:

```bash
trellis --autocomplete-install
```

It should modify your `.bash_profile`, `.zshrc` or similar.

### Virtualenv

trellis-cli uses [Virtualenv](https://virtualenv.pypa.io) to manage dependencies such as Ansible which it automatically activates and uses when running any `trellis` command.
But there's still a lot of times you may want to run `ansible-playbook` or `pip` manually in your shell. To make this experience seamless, trellis-cli
offers shell integration which automatically activates the Virtualenv when you enter a Trellis project, and deactivates when you leave it.

![venv integration](https://user-images.githubusercontent.com/295605/84097210-d8df6700-a9d1-11ea-9eaf-fbdbd6632d34.gif)

To enable this integration, add the following to your shell profile:

Bash (`~/.bash_profile`):
```bash
eval "$(trellis shell-init bash)"
```

Zsh (`~/.zshrc`):
```bash
eval "$(trellis shell-init zsh)"
```

## Usage

Run `trellis` for the complete usage and help.

Supported commands so far:

| Command | Description |
| --- | --- |
| `alias` | Generate WP CLI aliases for remote environments |
| `check` | Checks if Trellis requirements are met |
| `db` | Commands for database management |
| `deploy` | Deploys a site to the specified environment |
| `doctor` | Checks whether your servers are patched and up to date |
| `dotenv` | Template .env files to local system |
| `droplet` | Commands for DigitalOcean Droplets |
| `exec` | Exec runs a command in the Trellis virtualenv |
| `galaxy` | Commands for Ansible Galaxy |
| `info` | Displays information about this Trellis project |
| `init` | Initializes an existing Trellis project |
| `key` | Commands for managing SSH keys |
| `logs` | Tails the Nginx log files |
| `new` | Creates a new Trellis project |
| `open` | Opens user-defined URLs (and more) which can act as shortcuts/bookmarks specific to your Trellis projects |
| `provision` | Provisions the specified environment |
| `rollback` | Rollsback the last deploy of the site on the specified environment |
| `ssh` | Connects to host via SSH |
| `valet` | Commands for Laravel Valet |
| `vault` | Commands for Ansible Vault |
| `xdebug-tunnel` | Commands for managing Xdebug tunnels |

### `doctor`

`trellis doctor` checks whether your Trellis servers are up to date and prints the `trellis provision` command to fix anything that isn't (or can't be confirmed to be). On each server it compares the installed Nginx, PHP-FPM and MariaDB with what their apt sources and [php.net](https://www.php.net/releases/) offer, and checks for a required reboot, unattended-upgrades, and the Ubuntu release's end of support. It also checks whether the project's Trellis is on the latest release, and how ready SSH is for post-quantum cryptography: the key exchange and host keys each server's sshd offers, and the types of the keys in `public_keys`. Ubuntu's unattended-upgrades doesn't cover Nginx, PHP or MariaDB, since Trellis installs them from their own repositories.

It connects the same way `trellis provision` does. Without `--fix`, it never uses sudo and changes nothing on your servers.

```bash
# Every environment except development (environments still using the placeholder host are skipped)
trellis doctor

# Specific environments
trellis doctor production staging

# Only print problems
trellis doctor --quiet production

# Offer to run the suggested upgrades, then check again
trellis doctor --fix production
```

`--fix` runs the `trellis provision` command doctor prints, after asking for each environment. It upgrades Nginx, PHP and MariaDB to the newest packages from their current apt sources. It never switches PHP or MariaDB versions, and leaves Ubuntu's own packages and reboots to you.

Results are marked ✓ ok, `!` warning, ✗ failed, `?` couldn't verify, `·` info and `-` skipped. It exits with `0` when nothing failed, `1` when a check failed, and `2` when nothing failed but something couldn't be checked or verified, such as an unreachable server. `--offline` skips the php.net and GitHub lookups.

To run it from cron, `cd` into the project, use the full path to `trellis`, and use an SSH key that doesn't need a passphrase prompt. Connect once interactively first (e.g. `trellis ssh production`) so the server's host key is known. A vault password prompt can't work under cron, so the project needs a `.vault_pass` file rather than `ask_vault_pass`.

```bash
0 7 * * 1-5 cd /path/to/site/trellis && /opt/homebrew/bin/trellis doctor --quiet production
```

## Configuration
There are three ways to set configuration settings for trellis-cli and they are
loaded in this order of precedence:

1. global config (`$HOME/.config/trellis/cli.yml`)
2. project config (`trellis.cli.yml`)
3. project config local override (`trellis.cli.local.yml`)
4. env variables

The global CLI config (defaults to `$HOME/.config/trellis/cli.yml`)
and will be loaded first (if it exists).

Next, if a project is detected, the project CLI config will be loaded if it
exists at `trellis.cli.yml`. A Git ignored local override config is also
supported at `trellis.cli.local.yml`.

Finally, env variables prefixed with `TRELLIS_` will be used as
overrides if they match a supported configuration setting. The prefix will be
stripped and the rest is lowercased to determine the setting key.

Note: only string, numeric, and boolean values are supported when using environment
variables.

Current supported settings:

| Setting | Description | Type | Default |
| --- | --- | -- | -- |
| `allow_development_deploys` | Whether to allows deploy to the `development` env | boolean | false |
| `ask_vault_pass` | Set Ansible to always ask for the vault pass | boolean | false |
| `check_for_updates` | Whether to check for new versions of trellis-cli | boolean | true |
| `database_app` | Database app to use in `db open` (Options: `tableplus`, `sequel-ace`)| string | none |
| `load_plugins` | Load external CLI plugins | boolean | true |
| `open` | List of name -> URL shortcuts | map[string]string | none |
| `virtualenv_integration` | Enable automated virtualenv integration | boolean | true |
| `vm` | Options for dev virtual machines | Object | see below |

### `vm`
| Setting | Description | Type | Default |
| --- | --- | -- | -- |
| `manager` | VM manager (Options: `auto` (depends on OS), `lima`)| string | "auto" |
| `ubuntu` | Ubuntu OS version (Options: `22.04`, `24.04`, `26.04`)| string |
| `hosts_resolver` | VM hosts resolver (Options: `hosts_file`)| string |
| `instance_name` | Custom name for the VM instance | string | First site name alphabetically |
| `images` | Custom OS image | object | Set based on `ubuntu` version |
| `mount_type` | Lima mount type for site directories (Options: `9p`, `virtiofs`, `reverse-sshfs`) | string | `virtiofs` on macOS, `9p` on Linux |

#### `images`
| Setting | Description | Type | Default |
| --- | --- | -- | -- |
| `location` | URL of Ubuntu image | string | none |
| `arch` | Architecture of image (eg: `x86_64`, `aarch64`) | string | none |

Example config:

```yaml
ask_vault_pass: false
check_for_updates: true
load_plugins: true
open:
  site: "https://mysite.com"
  admin: "https://mysite.com/wp/wp-admin"
virtualenv_integration: true
vm:
  manager: "lima"
  instance_name: "custom-instance-name"  # Optional: Set a specific VM instance name
```

Example env var usage:
```bash
TRELLIS_ASK_VAULT_PASS=true trellis provision production
```

## Development

trellis-cli requires Go >= 1.18 (`brew install go` on macOS)

```bash
# Clone the repo
git clone https://github.com/roots/trellis-cli
cd trellis-cli

# Build the binary for your machine
go build

# Run tests (without integration tests)
go test -v -short ./...

# (Optional) Build the docker image for testing (requires `docker`)
make docker
# Alternatively, do not use cache when building the doccker image (requires `docker`)
make docker-no-cache

# Run all tests (requires `docker`)
make test
```

## Releasing

*This section only intended for the maintainers*

Publish a GitHub release with a new `vX.Y.Z` tag. The tag push runs the [`goreleaser` workflow](.github/workflows/release.yml), which builds the binaries, uploads them to the release, and updates the Homebrew formula in [roots/homebrew-tap](https://github.com/roots/homebrew-tap).

After it finishes, check that the release has binaries (e.g. `trellis_Linux_x86_64.tar.gz`). [setup-trellis-cli](https://github.com/roots/setup-trellis-cli) installs the latest release, so a release without binaries breaks CI deploys for every project using it with `No trellis-cli binary found for platform linux or arch x86_64`.

### Release token

The workflow publishes with the `GORELEASER_GITHUB_ACCESS_TOKEN` secret, not the default `GITHUB_TOKEN`, because it also pushes to `roots/homebrew-tap`. It's a fine-grained personal access token:

- **Name:** `trellis-cli GoReleaser`
- **Resource owner:** `roots`
- **Repository access:** `trellis-cli` and `homebrew-tap`
- **Permissions:** Contents: read and write

The token expires. When it does, the `GoReleaser release` step fails with `401 Bad credentials` and the release is left without binaries. Set a reminder to rotate it before its expiration date (shown in the owner's [token settings](https://github.com/settings/personal-access-tokens)).

To rotate it, any `roots` org owner can regenerate the token, or create a new one with the settings above, then save it to the secret:

```bash
gh secret set GORELEASER_GITHUB_ACCESS_TOKEN -R roots/trellis-cli
```

### Fixing a failed release

- If the workflow itself is fine (e.g. an expired token), fix the cause and re-run the failed `goreleaser` run. GoReleaser uploads to the existing release and keeps its notes.
- If the fix is a change to `.github/workflows/release.yml`, re-running uses the broken workflow from the tagged commit. Merge the fix, then move the tag to it. Only do this while the release has no binaries:

  ```bash
  git tag -f vX.Y.Z origin/master
  ```

  ```bash
  git push -f origin vX.Y.Z
  ```
- Action versions in the workflow must be tags that exist. For example, `sigstore/cosign-installer` only publishes full versions (`@v4.1.2`), not a major tag like `@v4`.

## Releasing Docker Images

*This section only intended for the maintainers*

```bash
make docker-no-cache

# docker tag rootsdev/trellis-cli-dev:latest rootsdev/trellis-cli-dev:YYYY.MM.DD.N
# where N is a sequential integer, starting from 1.
docker tag rootsdev/trellis-cli-dev:latest rootsdev/trellis-cli-dev:2019.08.12.1

# docker push rootsdev/trellis-cli-dev:YYYY.MM.DD.N
docker push rootsdev/trellis-cli-dev:2019.08.12.1
docker push rootsdev/trellis-cli-dev:latest
```

## Community

Keep track of development and community news.

- Join us on Discord by [sponsoring us on GitHub](https://github.com/sponsors/roots)
- Join us on [Roots Discourse](https://discourse.roots.io/)
- Follow [@rootswp on Twitter](https://twitter.com/rootswp)
- Follow the [Roots Blog](https://roots.io/blog/)
- Subscribe to the [Roots Newsletter](https://roots.io/subscribe/)
