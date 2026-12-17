# Contributing

Issues and pull requests are welcome. For security problems, follow [SECURITY.md](SECURITY.md) instead of opening a public issue.

## Development

You need Go 1.26 and Make. Run `make` to list the targets.

- Run `make lint test` before you open a pull request.
- `make test-live` runs the tests that need a systemd user manager on the machine.
- Keep the code formatted with `gofmt`; `make lint` checks it.

## License of contributions

By submitting a contribution, you agree that it is licensed under AGPL-3.0 and that the project author may also distribute it under other license terms, including commercial ones.
