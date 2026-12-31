# Vaulty

Vaulty lets an AI coding agent use your API keys without being handed them.

You store secrets in an encrypted vault on your machine and say what each one is for. The agent asks Vaulty to make an HTTP request or run a command with a secret, by name. Vaulty checks your limits, adds the secret, and removes its value from the output before the agent sees it.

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

# Say what each secret may be used for
vaulty set STRIPE_SECRET_KEY --domains api.stripe.com
vaulty set DATABASE_URL --commands psql,prisma

vaulty start                                   # unlock the vault in a background daemon

vaulty proxy GET https://api.stripe.com/v1/charges --secret STRIPE_SECRET_KEY
vaulty exec --secret DATABASE_URL -- npx prisma migrate deploy

vaulty list                                    # names and policies, never values
vaulty stop                                    # lock it again
```

`vaulty set` asks for the value, so it stays out of your shell history. You can also pipe one in, including multi-line values such as keys: `vaulty set DEPLOY_KEY < id_ed25519`.

- `proxy` and `exec` need the daemon. Changes made with `set`, `allow`, `rotate`, `remove` and `import` reach it at once.
- `exec` runs in your current directory and keeps going until the command finishes or you press Ctrl-C.
- To change a secret's limits, use `vaulty allow`. To change only its value, use `vaulty rotate`.
- The daemon locks itself after `idle_timeout` (8 hours by default).

### Passphrase

Vaulty looks for a way to unlock the vault in this order: an age identity file (`--identity` or `VAULTY_IDENTITY`), the OS keychain, `VAULTY_PASSPHRASE`, then a prompt.

`vaulty keychain save` stores the passphrase in your keychain. You need the keychain or `VAULTY_PASSPHRASE` for anything without a terminal, including the MCP server.

## Using it from an agent

### With Rivet

Rivet has Vaulty built in. Once a vault exists, its `vaulty.*` tools appear automatically, and `rivet vaulty <command>` runs any command from this README.

### As an MCP server

```bash
vaulty mcp init        # adds Vaulty to .mcp.json in this directory
```

Your MCP client starts the server itself. It opens the vault directly, so it doesn't need the daemon, and it notices when you add or change a secret.

| Tool | Does |
|------|------|
| `vaulty_request` | Makes an HTTP request with a secret |
| `vaulty_exec` | Runs a command with secrets as environment variables |
| `vaulty_list`, `vaulty_secret_metadata`, `vaulty_list_services` | Show names and policies, never values |
| `vaulty_check_access` | Lists the secrets allowed for a URL |

**You approve each use.** Vaulty has your MCP client show you the exact command or URL, and waits up to 5 minutes for your answer. The agent can't see or answer that prompt.

This needs a client that supports MCP elicitation. Without it, the use is refused. Set `auto_approve = true` on a secret to skip the question. If you widen a secret's limits while the server runs, it asks anyway until it restarts.

## Policies

Policies live in `vaulty.toml`, which `set` and `allow` edit for you. It holds no secret values, so it is safe to commit. Vaulty uses the first file it finds in `./`, `./.vaulty/` or `~/.config/vaulty/`. YAML works too.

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
inject_as = "bearer"

[secrets.DATABASE_URL]
allowed_commands = ["psql", "prisma"]
```

| Setting | Controls |
|---------|----------|
| `allowed_domains` | Hosts `proxy` may send the secret to |
| `allowed_commands` | Programs `exec` may give the secret to |
| `inject_as` | How `proxy` sends it: `bearer` (default), `basic`, `header` (with `header_name`) or `query` (as `key=`) |
| `also_inject` | Other secrets `exec` adds alongside this one, such as an AWS key ID |
| `auto_approve` | Skips the approval prompt in the MCP server |

**Which uses are allowed**

| The secret has | `proxy` | `exec` |
|----------------|---------|--------|
| No `[secrets.NAME]` entry, such as after an import | Refused | Refused |
| Only domains | Those hosts | Refused |
| Only commands | Refused | Those commands |
| Both lists | Those hosts | Those commands |
| An entry with neither list | Any https host | Any command |

**Domains** match exactly, so list each subdomain. Add a port (`localhost:3000`) to allow only that one. Requests must use https, except to your own machine or to an entry written as `http://host`. Redirects to another host are returned, not followed.

**Commands** match the program itself, found through your `PATH`. `psql` doesn't allow `./psql` or `echo psql`. An entry can include arguments (`aws s3`) or be a full path. `prisma` also allows it through `npx`, `bunx`, `uvx`, `bundle exec`, and the `exec`, `dlx` and `x` commands of npm, pnpm, yarn and bun. Allow others in full, such as `uv run prisma`, but note that some will run a file of that name in the current directory.

A secret with `allowed_commands` runs without a shell, so its commands can't use pipes, redirects, `&&` or `$(...)`. Write `$NAME` where you need the value, in single quotes so your own shell leaves it alone:

```bash
vaulty exec --secret DATABASE_URL -- psql '$DATABASE_URL' -c 'select 1'
```

**After editing `vaulty.toml` by hand,** run `vaulty reload` for the daemon, or restart your MCP client. Reloading needs your passphrase or key, so that an agent can't loosen a limit by editing the file. It lists every limit that changed, so check that they are yours. `set` and `allow` only apply the secret you name.

There is an annotated example in [`vaulty.example.toml`](vaulty.example.toml), and ready-made policies for common services in [`templates/`](templates/).

## Security

**What Vaulty does**

- Encrypts the vault with [age](https://age-encryption.org/), using a passphrase or team keys.
- Keeps secret values out of the agent's context, your MCP config and `.env` files.
- Replaces values in output with `[VAULTY:NAME]`, including their base64, hex, URL-encoded and JSON-escaped forms.
- Enforces each secret's limits before using it.
- Keeps the vault's passphrase away from the commands it runs.
- Asks for a token on its HTTP port and refuses web pages.
- Logs each use and each denial to `~/.config/vaulty/audit.log`, without values.
- Clears stored secrets from memory when it stops.

**What it doesn't do**

- **Contain a command.** An allowed program has the real secret and can send it anywhere or write it to a file. Some can run other programs, such as `psql` with `\!`, and `npx` runs whatever the project has installed. Redaction only covers output, and only the forms above. A reversed or split value gets through.
- **Tell you from the agent.** Any process running as you can use the running daemon, within the limits you set. Approval prompts exist only in the MCP server.
- **Protect an unlocked vault.** If the agent has a shell and the vault opens without a prompt, through the keychain or `VAULTY_PASSPHRASE`, it can export your secrets or change their limits. Where that matters, leave the passphrase out of both and type it into `vaulty start`.

So use keys with the least access that works, and prefer `proxy` to `exec`.

The HTTP port is for tools that can't use the socket. They send the contents of `~/.config/vaulty/daemon.token` as a bearer token. Set `http_port = 0` to turn it off.

## Teams

A vault can be encrypted to several people's age keys instead of a shared passphrase:

```bash
age-keygen -o ~/age-key.txt            # each person, once
export VAULTY_IDENTITY=~/age-key.txt   # each person, to unlock

vaulty team add ~/age-key.txt          # your own key first; switches from the passphrase to keys
vaulty team add age1abc...             # then each public key
vaulty team list
```

Adding or removing a key re-encrypts the vault straight away. Vaulty refuses a change that would lock you out. Removing the last key goes back to a passphrase.

Share the vault file, the `.vaulty/recipients` file next to it, and `vaulty.toml`. Keep private keys to yourself.

After `vaulty team remove <key>`, rotate every secret that person could read, because they may have kept a copy.

Named vaults share one list of keys. After a change, the others are re-encrypted the next time you save a secret in them.

## Moving secrets in and out

| Format | Import | Export |
|--------|--------|--------|
| Encrypted snapshot | `import --from <file>` | `export --out <file>` |
| `.env` | `import-env <file>` | `export-env` |
| Docker Compose | `import-docker <file>` | `export-docker` |
| Kubernetes Secret | `import-k8s <file>` | `export-k8s --name <name>` |
| Rails credentials | `import-rails` | `export-rails` |

Imported secrets can't be used until you say what for, with `vaulty allow`.

Exports print real values only with `--reveal`. Files written with `--out` are readable only by you.

`vaulty backend list`, `backend secrets <backend>` and `backend pull <backend> <secret>` copy secrets from AWS Secrets Manager, GCP Secret Manager, HashiCorp Vault, 1Password or Azure Key Vault into the local vault. Define each one under `[backends.<name>]` in `vaulty.toml`. They use the provider's own CLI, so install that and sign in first. Pulled secrets need `vaulty allow` too.

For Azure Key Vault, install [`az`](https://learn.microsoft.com/cli/azure/install-azure-cli) and run `az login`:

```toml
[backends.azure]
type = "azure-key-vault"
azure_vault = "my-vault"   # the name, not the URL
```

```bash
vaulty backend pull azure DATABASE-URL            # stored as DATABASE_URL
vaulty allow DATABASE_URL --commands psql
```

Key Vault names can't contain underscores, so hyphens become underscores in the local vault, and a name that starts with a digit gets a leading `_`. Upper and lower case stay as you typed them. If that name is taken by a secret that was never pulled from this backend, the pull stops. Otherwise it replaces the value and keeps the limits. Choose any name with `--as <NAME>`.

## Commands

| Command | Does |
|---------|------|
| `init` | Creates a vault (`--local` for a project vault in `.vaulty/`) |
| `set`, `rotate`, `remove`, `list` | Manage secrets |
| `allow <NAME>` | Changes what a secret may be used for (`--domains`, `--commands`) |
| `start`, `stop` | Run the daemon (`--foreground` to stay attached) |
| `reload` | Applies hand edits of `vaulty.toml` to the daemon |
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
