<div align="center">

<img src="docs/assets/logo.svg" alt="AI Command Gateway logo" width="120">

# AI Command Gateway

**Give your AI agent a short list of sandboxed host commands, not your shell.**

[![Release](https://img.shields.io/github/v/release/KopiasCsaba/ai-command-gateway)](https://github.com/KopiasCsaba/ai-command-gateway/releases/latest)
[![CI](https://github.com/KopiasCsaba/ai-command-gateway/actions/workflows/ci.yml/badge.svg)](https://github.com/KopiasCsaba/ai-command-gateway/actions/workflows/ci.yml)
[![Go 1.26](https://img.shields.io/badge/Go-1.26-00ADD8?logo=go&logoColor=white)](go.mod)
[![License: AGPL-3.0](https://img.shields.io/badge/License-AGPL--3.0-blue)](LICENSE)

</div>

<p align="center"><img src="docs/assets/demo.gif" alt="Terminal demo: the gateway writes a skill for the agent, the agent starts and stops a Docker container through it, and requests outside the allowed parameters are refused"></p>

AI Command Gateway lets your agent run approved commands on a Linux host while it stays in its sandbox. You decide which commands it can request, which arguments it can supply, and what each command can access in its own sandbox. The commands describe themselves over HTTP, and the gateway generates a SKILL.md for your agent.

## Why

An agent in a container or VM sometimes needs a few things only the host can do: flash a board, reset an emulator, query the GPU. The usual ways to allow that, such as mounting the Docker socket, handing over an SSH key or a shell, or adding a sudoers rule, give the agent far more than those few actions. AI Command Gateway exposes only the commands you name, with the arguments you allow, each run in its own sandbox.

| Need | Usual way | Risk | With the gateway |
| --- | --- | --- | --- |
| Control one container | Mount `docker.sock` | Root-equivalent: any container, any host mount | `start`, `stop` and `status` for one fixed container |
| Run a deploy or remote task | SSH key or shell | Everything your user can do | A script that does only that task, with typed parameters |
| Flash a board | Pass the USB bus into the container | Every device on the bus | A flash script with the board fixed and the firmware path checked by a pattern |

The Docker row has a worked example: [limit an agent to one container](#tutorial-limit-an-agent-to-one-container).

## Features

- **Per-client tokens and app allowlists.** Each client has its own token, sees only the apps granted to it, and manages only its own jobs.
- **Typed parameters.** `int`, `float`, `bool`, `enum`, `string` and `regexp` values map to a flag, an environment variable or the positional argument. Unknown keys are rejected, and client values are never expanded or passed through a shell.
- **A systemd sandbox per job.** Each job is a transient systemd user service. Reusable profiles (`strict`, `network`, `gpu`, ...) define what it may access.
- **No root, one static binary.** Runs as your regular user. The example apps and profiles are bundled in the binary.
- **Jobs survive gateway restarts.** systemd owns running jobs, and the gateway finds them again on startup.
- **Self-describing.** `GET /apps` lists the apps a client may run, and the gateway writes a SKILL.md with that list to the paths you list in `skill_files` each time it starts.
- **Check before you grant.** `check` validates the configuration, `explain` previews the exact command line and systemd settings, and `test` runs each app's self-test through systemd.
- **Tested at the boundary.** Fuzz-tested parameter parsing and live tests against a real systemd user manager.

## How it works

```mermaid
flowchart LR
    A["Agent<br/>(container, VM or sandbox)"] -->|"HTTP + token:<br/>app name, JSON parameters"| G["AI Command Gateway<br/>127.0.0.1:8765"]
    G -->|"checks, then<br/>systemd-run --user"| J["Job: your command<br/>in its own systemd sandbox"]
    J -.->|"status, exit code, output"| G
```

1. **You define an app.** An app is a command and its rules: the executable, fixed arguments, the parameters a client may set, and its sandbox profiles. For example, `demo-web-container` controls one container.
2. **The agent asks for a run.** It sends `{"params": {"action": "stop"}}` to `POST /apps/demo-web-container/run`. It cannot change the container or add command-line options.
3. **The gateway checks the request.** If the client may use the app and the parameters are valid, the gateway runs your command as a new job in its own sandbox and returns its status and output.

## Install

Requirements:

- Linux with a systemd user manager, and `systemctl`, `systemd-run` and `journalctl` on your `PATH`
- systemd 257 or newer for the bundled `strict` profile. On older versions, read [Older systemd versions](docs/sandbox.md#older-systemd-versions) first.

Download the binary for your architecture (`amd64` or `arm64`), verify it, and install it on your `PATH`:

```bash
ARCH=amd64
URL=https://github.com/KopiasCsaba/ai-command-gateway/releases/latest/download
curl -fLO "$URL/ai-command-gateway-linux-$ARCH"
curl -fLO "$URL/SHA256SUMS"
sha256sum --ignore-missing -c SHA256SUMS
install -D -m 755 "ai-command-gateway-linux-$ARCH" ~/.local/bin/ai-command-gateway
```

Or build from source with `make build` (Go 1.26 and Make); the binary is written to `bin/ai-command-gateway`.

## Quick start

Run these as your regular user, without `sudo`:

```bash
ai-command-gateway init    # starter configuration in ~/.config/ai-command-gateway/
ai-command-gateway serve   # listens on 127.0.0.1:8765, logs each request
```

`init` prints a token for the client `local` and saves it in `tokens/local`. **Keep the token private.** Anyone with the token who can reach the gateway can use that client's apps.

In a second terminal, run [`system-info`](examples/apps.d/system-info.yml), the only app enabled by default. It runs `uname -sr`:

```bash
curl -sS -H "Authorization: Bearer $(cat ~/.config/ai-command-gateway/tokens/local)" \
  -d '{"params": {}}' 'http://127.0.0.1:8765/apps/system-info/run?wait=3s'
```

The response, formatted:

```json
{
  "id": "3f9c2b7e8a1d4c6f9b0e2a5d7c8f1e3b",
  "app": "system-info",
  "status": "finished",
  "exit_code": 0,
  "created": "2026-12-17T09:30:12.418265Z",
  "finished": "2026-12-17T09:30:12.702931Z",
  "output": "Linux 6.8.0-50-generic\n",
  "truncated": false,
  "cursor": "..."
}
```

If the job is still active when `wait` ends, the gateway answers `202` with the job's status, and you follow it with `GET /jobs/ID` and `GET /jobs/ID/logs`. `ai-command-gateway curl` prints ready-to-paste commands for these and the other endpoints.

## Connect your agent

The gateway can write a SKILL.md for your agent: the gateway's address, the client's token, a short API guide, and the `GET /apps` response for the client (every app it may run, with its parameters). List the file paths under the client in `config.yml`. For Claude Code, uncomment or add:

```yaml
clients:
  local:
    skill_files:
      - ~/.claude/skills/ai-command-gateway/SKILL.md
```

`serve` writes the file on every start, creates missing folders, overwrites an existing file and logs a line such as `updated ~/.claude/skills/ai-command-gateway/SKILL.md: client "local", 2 apps with their parameters`. Restart the gateway after you change apps, so the skill matches them. The starter `config.yml` has these paths for Claude Code, Codex, OpenCode and pi, commented out; see [`skill_files`](docs/configuration.md#skill_files). `ai-command-gateway skill [CLIENT]` prints the same text to the terminal.

Anything that can make HTTP requests can also use the [HTTP API](docs/http-api.md) directly.

> [!IMPORTANT]
> The SKILL.md contains the client's token, so the gateway writes it with mode `0600`. Keep it out of version control and shared folders, and give each agent its own client and token ([Add a client](docs/configuration.md#add-a-client)).

**Reaching the gateway.** By default the gateway listens only on the host's loopback address, `127.0.0.1`. The `listen` setting in `config.yml` takes a list of numeric IP addresses, and every address uses the same `port`:

```yaml
listen: [127.0.0.1, 192.168.122.1]   # default: [127.0.0.1]
port: 8765
```

- **Same host and network namespace:** use `http://127.0.0.1:8765` directly.
- **Docker on Linux:** give the agent's container its own network with a fixed gateway address, and let the gateway listen on that address too:

  ```bash
  docker network create --subnet 172.30.0.0/24 --gateway 172.30.0.1 agent-net
  docker run --network agent-net ...   # the agent reaches http://172.30.0.1:8765
  ```

  ```yaml
  listen: [127.0.0.1, 172.30.0.1]
  ```

  The host holds `172.30.0.1` only while the network exists, so create the network before you start the gateway. Use the IP address in the agent's URL, not `host.docker.internal`, because the gateway refuses host names in the `Host` header. A host firewall can block traffic from containers to the host; allow port 8765 on that bridge if requests time out. `--network host` also works, but it is not recommended: the container then shares every host port and service on loopback, not just the gateway.
- **VM, remote machine, or a sandbox with its own network namespace:** there, `127.0.0.1` is the agent's own machine, not the host. Choose one of these:
  - **SSH tunnel (recommended):** keep the default `listen` and forward the port from the agent's side, for example `ssh -N -L 8765:127.0.0.1:8765 user@host`. Keep the same port number on both sides, because the gateway rejects a `Host` header with a different port.
  - **Extra listen address:** add a host address that the agent can reach to `listen`, such as the host's address on a VM bridge or a Docker network, and point the agent at `http://THAT-IP:8765`. The traffic is plain HTTP and includes the token, so add only addresses on networks you trust. `0.0.0.0` or `::` listens on every interface.

## Use cases

- **Flash real hardware.** Send a firmware build to a specific development board without giving the agent direct access to your USB devices, tooling or config.
- **Manage test environments.** Start, stop, or reset an Android emulator or a test sandbox between runs without handing over control of the whole machine.
- **Use apps without sharing credentials.** Let the agent open a ticket or check a CI build through a script on the host. The script uses your credentials and returns the result, not the token.

### Tutorial: limit an agent to one container

This tutorial locks an agent down to one Docker container, `demo-web`, step by step. The agent can start it, stop it or ask for its status, and nothing else. It never touches the Docker socket. A fixed host script does, and the script runs only three commands on one container. The shipped bundle [`demo-web-container`](examples/apps.d/demo-web-container.disabled/demo-web-container.yml) is the finished result, and each step below shows what it takes away from the agent. `ai-command-gateway init` has already copied the bundle to `~/.config/ai-command-gateway/apps.d/`.

1. **Create the container yourself.** The agent never creates containers, so there is nothing to start until you do:

   ```bash
   docker run -d --name demo-web -p 127.0.0.1:18080:80 busybox sh -c 'mkdir -p /www && echo "hello from demo-web, started $(date +%T)" > /www/index.html && exec httpd -f -p 80 -h /www'
   ```

2. **Enable the bundle.** Remove the `.disabled` suffix from the folder name:

   ```bash
   mv ~/.config/ai-command-gateway/apps.d/demo-web-container.disabled ~/.config/ai-command-gateway/apps.d/demo-web-container
   ```

3. **Put the power in a fixed script.** The agent runs `run.sh`, not `docker`. The container name and the Docker commands are written into the script, and the agent chooses only the `action`:

   ```sh
   name=demo-web
   case "${1:-}" in
     start) docker start "$name" >/dev/null && echo "$name started" ;;
     stop) docker stop -t 2 "$name" >/dev/null && echo "$name stopped" ;;
     status) docker inspect -f '{{.State.Status}}' "$name" 2>/dev/null | grep . || echo missing ;;
     *) echo "usage: run.sh start|stop|status" >&2; exit 2 ;;
   esac
   ```

   The script talks to the Docker socket on the agent's behalf, and the agent never sees the socket. Access to that socket is root-equivalent on the host, which is why the script and the `action` enum must stay this narrow.

4. **Sandbox the script.** The app file lists the profiles the job runs under:

   ```yaml
   profiles: [strict, unix-sockets]
   params:
     action: {positional: true, type: enum, choices: [start, stop, status], required: true, description: What to do with the container}
   ```

   `strict` takes away the network, the writable system, your home directory and every device, and it limits the job to 256M of memory and 60 seconds. `unix-sockets` allows only `AF_UNIX`, which is what reaching a local socket such as Docker's needs. The sandbox does not limit what the Docker socket itself can do. The script and the enum do that.

5. **Grant it to a client.** Add `demo-web-container` to the client's `apps` list in `~/.config/ai-command-gateway/config.yml`, then check the configuration:

   ```yaml
   clients:
     local:
       apps: [system-info, demo-web-container]
   ```

   ```bash
   ai-command-gateway check
   ```

   A client can use only the apps on its list.

6. **Prove the limits.** `explain` shows what the gateway would run, without running it:

   ```bash
   ai-command-gateway explain demo-web-container '{"action":"stop"}'
   ```

   It prints the `argv`, `["<APP_DIR>/run.sh", "stop"]` (where `<APP_DIR>` is the bundle's folder), and the systemd properties, among them `PrivateNetwork=yes`, `ProtectHome=tmpfs`, `PrivateDevices=yes`, `RestrictAddressFamilies=AF_UNIX` (from `unix-sockets`, after `strict`'s line), `MemoryMax=256M` and `RuntimeMaxSec=60s`. Anything outside the enum is refused:

   ```bash
   ai-command-gateway explain demo-web-container '{"action":"rm"}'
   # ai-command-gateway: invalid parameter action   (exit 1)
   ai-command-gateway explain demo-web-container '{"action":"stop","name":"db"}'
   # ai-command-gateway: unknown parameter   (exit 1)
   ```

   The app's own test runs `status` in the real sandbox:

   ```bash
   ai-command-gateway test demo-web-container
   ```

7. **Restart the gateway and call it.** Restart `ai-command-gateway serve` to load the app. The allowed request:

   ```bash
   curl -sS -H "Authorization: Bearer $(cat ~/.config/ai-command-gateway/tokens/local)" \
     -d '{"params":{"action":"status"}}' 'http://127.0.0.1:8765/apps/demo-web-container/run?wait=3s'
   ```

   `status` prints `missing` if you skipped step 1. A request outside the enum fails before anything runs:

   ```bash
   curl -sS -H "Authorization: Bearer $(cat ~/.config/ai-command-gateway/tokens/local)" \
     -d '{"params":{"action":"rm"}}' 'http://127.0.0.1:8765/apps/demo-web-container/run?wait=3s'
   # The gateway answers HTTP 400 with: {"error":"invalid parameter action"}
   ```

**Don't widen this.** Don't turn the container name into a parameter, and don't add a free-form argument. The fixed script and the enum are the only things between the agent and the Docker socket.

## Security model

- **Loopback by default.** `listen` defaults to `[127.0.0.1]`. You can add other numeric IP addresses, but the API is plain HTTP, so anyone on those networks can read the tokens in transit. For remote clients, prefer a protected tunnel such as SSH port forwarding.
- **Host header check.** Only `localhost` or a numeric IP address with the listening port is accepted, which defeats DNS rebinding through a browser. Host names get `403`.
- **Bearer tokens.** Each client has its own 64-character hex token in a `0600` file. The gateway refuses token files that others can read and configuration files that others can write.
- **Per-client access.** A client sees and runs only the apps granted to it. Only the client that started a job can view, stop or restart it.
- **Rate limits.** `requests_per_minute` per client (default 120), with a separate budget for stop requests. After 60 failed authentications in a minute, unauthenticated requests get `429`; valid tokens still work.
- **Strict input.** Unknown keys in the request and unknown parameters are rejected. Values are type-checked, a value the program could take for an option (one starting with `-`) is rejected unless the parameter allows it, and client values are never expanded. Nothing runs through a shell.
- **Secrets stay out of logs.** Values of `env` parameters are redacted in the request log, and a request with one keeps no parameters in the job's recovery data.
- **Explicit sandboxing.** The gateway adds no profile on its own: an app without `strict` or equivalent settings runs with your normal user permissions. `check` warns about every app that does not list `strict` first.

> [!WARNING]
> AI Command Gateway is provided as is, without any guarantees. It passes your profiles and settings to systemd and does not judge whether they are safe or give a command more access than it needs. It assumes you understand systemd sandboxing and how your agents are configured. Read [Sandbox settings](docs/sandbox.md) before you grant an app.

## Compared to

| Approach | What the agent gets |
| --- | --- |
| Docker socket | Control of the host's containers, often root-equivalent |
| SSH key or shell | Everything your user can do |
| sudoers rule | Root for the listed commands; argument wildcards are easy to get wrong |
| SSH forced command | One command per key; you parse `SSH_ORIGINAL_COMMAND` and sandbox it yourself |
| MCP server | Whatever tools that server implements; isolation and argument checks are up to it |
| AI Command Gateway | Named apps with typed parameters, each run in its own systemd sandbox, per-client tokens, plain HTTP |

## Documentation

- [Configuration](docs/configuration.md): where the configuration lives, `config.yml` settings, adding a client
- [Apps](docs/apps.md): app settings, parameters, variables, tests, app files and bundles
- [Sandbox settings](docs/sandbox.md): the `strict` profile, the other profiles, older systemd versions, example apps
- [HTTP API](docs/http-api.md): endpoints, run requests, job fields, logs, errors
- [Jobs and recovery](docs/jobs.md): limits, stopping and restarting jobs, gateway restarts, logging
- [Examples](examples/): the starter configuration that `init` installs
- `ai-command-gateway help`: the list of commands

## Status

Pre-1.0 (0.8.x). The configuration format and HTTP API may still change; see [CHANGELOG.md](CHANGELOG.md).

---

[Contributing](CONTRIBUTING.md) · [Security](SECURITY.md) · [Changelog](CHANGELOG.md)

## License

AI Command Gateway is available under the [GNU AGPL-3.0](LICENSE). You may use, modify, and redistribute it under the license terms. If you run a modified version as a network service, you must offer its source code to its users.

For a commercial license, [contact the author](https://kopiascsaba.hu/#contact).

## Support

If you find AI Command Gateway useful, you can support its development:

[![GitHub Sponsors](https://img.shields.io/badge/GitHub%20Sponsors-%E2%9D%A4-db61a2?logo=githubsponsors&logoColor=white)](https://github.com/sponsors/KopiasCsaba)
