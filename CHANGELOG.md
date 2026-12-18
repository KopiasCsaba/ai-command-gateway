# Changelog

All notable changes to this project are documented in this file. The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## Unreleased

### Changed

- `listen` is now a list of numeric IP addresses (default `[127.0.0.1]`), and the port moved to a separate `port` setting. Any IP address is accepted, not only loopback. To update an existing `config.yml`, replace `listen: 127.0.0.1:8765` with `listen: [127.0.0.1]` and `port: 8765`. The old form is refused with a message that says how to change it.
- The `Host` header check accepts `localhost` or any numeric IP address with the listening port, and still refuses host names.

## 0.8.0 - 2026-12-17

### Added

- First public release: an HTTP gateway that runs allowlisted host commands with typed parameters, each job in its own systemd user service sandbox, with per-client tokens, job recovery after gateway restarts, and per-client `skill_files` that the gateway fills with a SKILL.md listing the client's apps each time it starts.
- Release binaries for Linux amd64 and arm64, with `SHA256SUMS`.
- Documentation in `docs/`.
- A `demo-web-container` example bundle that starts, stops or checks one fixed Docker container.
