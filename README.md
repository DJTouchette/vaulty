# Vaulty

Vaulty lets an AI coding agent use your API keys without being handed them.

You store secrets in an encrypted vault on your machine. The agent asks Vaulty to make an HTTP request or run a command with a secret, by name. Vaulty checks the policy you set, adds the secret, and removes its value from the output before the agent sees it.

Everything runs locally, with no account or telemetry. Vaulty works on its own, as an MCP server, or inside [Rivet](https://github.com/djtouchette/rivet) as the `vaulty.*` tools.

**Read [what Vaulty does and doesn't protect against](#security) before relying on it.** It keeps secrets out of prompts, logs and config files. It is not a sandbox for a hostile agent.

## Install

```bash
go install github.com/djtouchette/vaulty/cmd/vaulty@latest
```

Prebuilt binaries for Linux, macOS and Windows are on the [releases page](https://github.com/djtouchette/vaulty/releases).

## Quick start

```bash
vaulty init                                    # create the vault, choose a passphrase

# Set a limit for both kinds of use. See "Policies" below.
vaulty set STRIPE_SECRET_KEY --domains api.stripe.com --commands stripe
vaulty set DATABASE_URL --commands psql,prisma

vaulty start                                   # unlock the vault in a background daemon

vaulty proxy GET https://api.stripe.com/v1/charges --secret STRIPE_SECRET_KEY
vaulty exec --secret DATABASE_URL -- npx prisma migrate deploy

vaulty list                                    # names and policies, never values
vaulty stop                                    # lock it again
```

`vaulty set` asks for the value, so it stays out of your shell history. Running `set` on an existing secret replaces its policy as well; use `vaulty rotate` to change only the value.

- `proxy` and `exec` need the daemon to be running.
- The daemon reads the vault and config when it starts. Restart it after `set`, `rotate` or `remove`.
- `exec` runs in the directory where you started the daemon, not your current one.
- The daemon locks itself after `idle_timeout` (8 hours by default).

### Passphrase

Vaulty looks for a way to unlock the vault in this order: an age identity file (`--identity` or `VAULTY_IDENTITY`), the OS keychain, `VAULTY_PASSPHRASE`, then a prompt.

`vaulty keychain save` stores the passphrase in your keychain. You need the keychain or `VAULTY_PASSPHRASE` for anything without a terminal, including the MCP server and piping a value into `vaulty set`.

## Using it from an agent

### With Rivet

Rivet has Vaulty built in. Once a vault exists, its `vaulty.*` tools appear automatically, and `rivet vaulty <command>` runs any command from this README.

### As an MCP server

```bash
vaulty mcp init        # adds Vaulty to .mcp.json in this directory
```

Your MCP client starts the server itself. It reads the vault directly, so it doesn't need the daemon.

| Tool | Does |
|------|------|
| `vaulty_request` | Makes an HTTP request with a secret |
| `vaulty_exec` | Runs a shell command with secrets as environment variables |
| `vaulty_list`, `vaulty_secret_metadata`, `vaulty_list_services` | Show names and policies, never values |
| `vaulty_check_access` | Lists the secrets allowed for a URL |
| `vaulty_approve`, `vaulty_pending` | Confirm or list uses that are waiting |

Unless a secret has `auto_approve = true`, each use has to be confirmed with `vaulty_approve` within 5 minutes. **The agent can make that call itself.** To put a person in the loop, have your MCP client ask before it runs `vaulty_approve`.

## Policies

Policies live in `vaulty.toml`. It holds no secret values, so it is safe to commit. Vaulty uses the first file it finds in `./`, `./.vaulty/` or `~/.config/vaulty/`. YAML works too.

```toml
[vault]
path = "~/.config/vaulty/vault.age"
idle_timeout = "8h"
socket = "/tmp/vaulty.sock"
http_port = 19876              # localhost only; 0 turns it off
notifications = true           # desktop notification when a use is denied

[secrets.STRIPE_SECRET_KEY]
description = "Stripe live key"            # shown to agents
allowed_domains = ["api.stripe.com"]
allowed_commands = ["stripe"]
inject_as = "bearer"

[secrets.DATABASE_URL]
allowed_commands = ["psql", "prisma"]
```

| Setting | Controls |
|---------|----------|
| `allowed_domains` | Hosts `proxy` may send the secret to. Exact match, so list each subdomain |
| `allowed_commands` | Commands `exec` may give the secret to |
| `inject_as` | How `proxy` sends it: `bearer` (default), `basic`, `header` (with `header_name`) or `query` (as `key=`) |
| `auto_approve` | Skips confirmation in the MCP server |

Two things to know:

- **An empty list allows everything.** The two lists are separate: a secret with only `allowed_domains` can still be used by *any* `exec` command.
- **`allowed_commands` is a plain text match**, not a check of which program runs. Allowing `psql` also allows `echo psql; anything-else`. It catches mistakes, not intent.

There is an annotated example in [`vaulty.example.toml`](vaulty.example.toml), and ready-made policies for common services in [`templates/`](templates/).

## Security

**What Vaulty does**

- Encrypts the vault with [age](https://age-encryption.org/), using a passphrase or team keys.
- Keeps secret values out of the agent's context, your MCP config and `.env` files.
- Replaces values in output with `[VAULTY:NAME]`, including their base64 and URL-encoded forms.
- Refuses `proxy` requests to hosts that aren't on the secret's list.
- Logs each use and each denial to `~/.config/vaulty/audit.log`, without values.
- Clears stored secrets from memory when it stops.

**What it doesn't do**

- **Contain a command.** A program run by `exec` has the real secret and can send it anywhere or write it to a file. Redaction only covers its output, and only the forms above. A reversed or split value gets through.
- **Tell you from the agent.** Any process running as you can use the running daemon, and any local process can reach its HTTP port. Set `http_port = 0` if you only need the socket.
- **Hide your exports.** If the agent has a shell and the vault can be unlocked without a prompt, it can run the export commands below.

So use keys with the least access that works, prefer `proxy` to `exec`, and set both lists on every secret.

## Teams

A vault can be encrypted to several people's age keys instead of a shared passphrase:

```bash
age-keygen -o ~/age-key.txt          # each person, once
vaulty team add age1abc...           # add each public key
vaulty team list
vaulty set SOME_KEY --domains api.example.com   # saving re-encrypts for the new list

export VAULTY_IDENTITY=~/age-key.txt # each person, to unlock
vaulty start
```

**`team add` and `team remove` only change the list.** The vault is re-encrypted for that list the next time you save a secret with `set` or `rotate`. Until then a new member can't open it and a removed one still can. After the first re-encryption, the passphrase no longer works.

Share the vault file, the `.vaulty/recipients` file next to it, and `vaulty.toml`. Keep private keys to yourself.

After `vaulty team remove <key>`, rotate every secret that person could read. That re-encrypts the vault, and they may have kept a copy.

## Moving secrets in and out

| Format | Import | Export |
|--------|--------|--------|
| Encrypted snapshot | `import --from <file>` | `export --out <file>` |
| `.env` | `import-env <file>` | `export-env` (add `--reveal` for values) |
| Docker Compose | `import-docker <file>` | `export-docker` |
| Kubernetes Secret | `import-k8s <file>` | `export-k8s --name <name>` |
| Rails credentials | `import-rails` | `export-rails` |

> `export-docker`, `export-k8s` and `export-rails` print **real values**. Only `export-env` hides them by default.

`vaulty backend list`, `backend secrets <backend>` and `backend pull <backend> <secret>` copy secrets from AWS Secrets Manager, GCP Secret Manager, HashiCorp Vault or 1Password into the local vault. Define each one under `[backends.<name>]` in `vaulty.toml`.

## Commands

| Command | Does |
|---------|------|
| `init` | Creates a vault (`--local` for a project vault in `.vaulty/`) |
| `set`, `rotate`, `remove`, `list` | Manage secrets |
| `start`, `stop` | Run the daemon (`--foreground` to stay attached) |
| `proxy <METHOD> <URL>` | Makes a request (`--secret`, `--header`, `--body`) |
| `exec -- <command>` | Runs a command (`--secret`, repeatable) |
| `mcp init`, `mcp start` | Set up or run the MCP server |
| `keychain save`, `delete`, `status` | Manage the stored passphrase |
| `team`, `backend`, `import*`, `export*` | See above |

`-V, --vault <name>` picks a named vault, and `-i, --identity <file>` an age key. Every command has `--help`.

## Integrations

- [systemd user service](packaging/systemd/)
- [VS Code](editors/vscode/), [Neovim](editors/neovim/) and [Waybar](editors/waybar/)
- [Example projects](examples/)

## Development

```bash
make build
make test
make vet
make lint                       # needs golangci-lint
./scripts/test-integration.sh   # cloud backends; needs Docker
```

This needs Go 1.25+.

## License

MIT
