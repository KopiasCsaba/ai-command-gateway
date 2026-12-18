# Changelog

All notable changes to this project are documented in this file. The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## 0.8.2 - 2026-12-18

### Added

- First public release: an HTTP gateway that runs allowlisted host commands with typed parameters, each job in its own systemd user service sandbox, with per-client tokens, job recovery after gateway restarts, and per-client `skill_files` that the gateway fills with a SKILL.md listing the client's apps each time it starts.
- Configurable listen addresses: `listen` takes a list of numeric IP addresses (default `[127.0.0.1]`) that share one `port`. The `Host` header check accepts `localhost` or a numeric IP address with the listening port and refuses host names.
- Release binaries for Linux amd64 and arm64, with `SHA256SUMS`.
- Documentation in `docs/`.
- A `demo-web-container` example bundle that starts, stops or checks one fixed Docker container.
