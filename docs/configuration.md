[Back to README](../README.md)

# Configuration

## Where the configuration lives

The gateway looks for its configuration in this order:

1. `--config PATH` (or `--config=PATH`) before the command, pointing to `config.yml` or its directory.
2. The `AI_COMMAND_GATEWAY_CONFIG` environment variable.
3. `$XDG_CONFIG_HOME/ai-command-gateway/`, normally `~/.config/ai-command-gateway/`.

Run `ai-command-gateway init` to create the files, or `ai-command-gateway init DIR` to create them in `DIR`. If `config.yml` already exists, `init` changes nothing and only validates it. It refuses to initialize a directory that has `tokens/`, `apps.d/` or `profiles.d/` but no `config.yml`, so a missing file never resets access controls.

Use `.yml`, not `.yaml`, for configuration and app files. Restart the gateway after changes. `ai-command-gateway check` validates the configuration without starting the gateway.

| Path | Contents |
| --- | --- |
| [`config.yml`](../examples/config.yml) | Listen address, job limits (`max_running`, `max_history`), `default_wait`, optional `min_free_memory`, and client settings |
| `tokens/NAME` | A unique 64-character hexadecimal token for client `NAME` (file mode `0600`) |
| [`apps.d/`](../examples/apps.d) | App definitions and bundles, see [Apps](apps.md) |
| [`profiles.d/*.conf`](../examples/profiles.d) | Reusable systemd settings, one `Key=Value` per line, see [Sandbox settings](sandbox.md) |
| [`schemas/*.json`](../examples/schemas) | JSON Schemas for editor completion and validation. Starter YAML files link to the schemas. |

The gateway refuses to load the configuration if the configuration directory, `config.yml`, `tokens/`, `apps.d/`, `profiles.d/` or a definition file in them is not owned by you or is writable by group members or other users. Token files must be regular files without any group or other permissions.

## config.yml settings

The starter `config.yml` sets every value explicitly:

| Setting | Starter value | Meaning |
| --- | --- | --- |
| `listen` | `[127.0.0.1]` | Numeric IP addresses to listen on, without a port. Leave it out to get `[127.0.0.1]`. A non-loopback address exposes plain HTTP, tokens included, to that network. `0.0.0.0` or `::` listens on every interface. |
| `port` | `8765` | The TCP port (1 to 65535) for every listen address. It is part of every job's unit name, see [Jobs and recovery](jobs.md). Stop running jobs before you change it. |
| `max_running` | `4` | Jobs that may be active at the same time (1 to 64) |
| `max_history` | `100` | Finished jobs kept in memory for status and logs (1 to 10000) |
| `default_wait` | `3s` | How long a run request without `wait` waits for the job to finish (0s to 30s) |
| `min_free_memory` | not set | Refuse new jobs while the host's `MemAvailable` is below this value, for example `"512M"` or `"2G"`. Quote the value. An app can override it. |
| `clients` | `local` | The clients and their settings |

Each entry under `clients:` accepts:

| Setting | Meaning |
| --- | --- |
| `apps` | The apps this client may see and run |
| `requests_per_minute` | Request budget per minute (1 to 6000, default 120). Stop requests have a separate budget of the same size. |
| `require_caller` | When `true`, every run request must include a `caller` with `starter` and `description`, see [HTTP API](http-api.md#run-a-job) |
| `skill_files` | Paths of SKILL.md files the gateway writes for this client, see below |

## skill_files

`skill_files` is a list of absolute paths, one per agent that should get a skill for this client. `~` and `${VARS}` are expanded like in other path settings. A relative path or a path listed twice is an error.

- `serve` writes every file on start, so the files match the apps the gateway loaded. Restart the gateway after you change apps. `check` writes nothing.
- An existing file is always overwritten, and missing folders are created.
- The file has mode `0600`, because it holds the client's token. A container agent that runs as another user cannot read it.
- A file that cannot be written is a warning in the `serve` log; the gateway still starts. Each written file is logged as `updated ~/...: client "NAME", N apps with their parameters`.
- The skill `name` is the name of the folder that holds the SKILL.md, for example `ai-command-gateway` for `~/.claude/skills/ai-command-gateway/SKILL.md`. OpenCode requires the name to match the folder. If the folder name is not lower-case words joined by hyphens, the name is `ai-command-gateway`.
- `check` and `serve` warn when a client has no `skill_files`.

```yaml
clients:
  local:
    apps: [system-info]
    skill_files:
      - ~/.claude/skills/ai-command-gateway/SKILL.md
```

The starter `config.yml` has a commented list with the folders of Claude Code, Codex, OpenCode and pi. Use one path per agent: OpenCode and pi also read `~/.claude/skills` and `~/.agents/skills`, so the same skill in two of those folders shows up twice. Two clients need different folder names, for example `.../ai-command-gateway-ci/SKILL.md`.

`ai-command-gateway skill [CLIENT]` prints the same text to the terminal.

## Add a client

Give each agent, script or CI job its own client. For example, to create a client named `ci`, run this in the configuration directory with an unused token filename:

```bash
(umask 077; openssl rand -hex 32 > tokens/ci)
```

Add the following entry under the existing `clients:` key in `config.yml`, then restart the gateway:

```yaml
ci:
  apps: [system-info]
  requests_per_minute: 60
  skill_files:
    - ~/.claude/skills/ai-command-gateway-ci/SKILL.md
```

Each client needs a distinct token. To hand the new client to an agent, list a [`skill_files`](#skill_files) path for it, or run `ai-command-gateway skill ci`.
