[Back to README](../README.md)

# Apps

An app is a command the gateway may run and the rules for running it. Apps live in `apps.d/` in the [configuration directory](configuration.md). A client can use an app only after you grant it in the client's `apps` list.

## App settings

An app defines an absolute executable path (`exec`), a `description`, and optional settings. The gateway rejects unknown keys.

| Setting | Purpose |
| --- | --- |
| `description` | Shown to clients in `/apps` and in the SKILL.md files (which embed the `/apps` response) |
| `exec` | Absolute path of the program |
| `args`, `env` | Fixed command arguments and environment variables |
| `params` | Values a client may supply |
| `profiles`, `properties` | Reusable profiles and additional systemd settings for this app |
| `singleton` | Allow only one running instance of the app at a time |
| `min_free_memory` | Reject new jobs when the host's `MemAvailable` falls below this threshold. Use `"512M"`, `"2G"`, or `"0"` to disable the check. Overrides the global setting. |
| `test` | A real job to run with the `test` command. Omit it for apps with unwanted side effects. |

### Parameters

Use `int`, `float`, `bool`, `enum`, `string`, or `regexp`. Each parameter maps to a `flag`, an `env` variable, or the single `positional` argument. Fixed arguments come first, followed by flags in declaration order, then the positional argument. A `bool` parameter adds its flag only when the value is `true`.

| Key | Purpose |
| --- | --- |
| `type` | `int`, `float`, `bool`, `enum`, `string`, or `regexp` |
| `flag`, `env`, `positional` | Where the value goes: after a flag, into an environment variable, or as the positional argument. Use exactly one. An app can have at most one positional parameter. |
| `description` | Shown to clients |
| `required` | The client must send the parameter |
| `default` | The value used when the client omits the parameter |
| `min`, `max` | Bounds for `int` and `float` |
| `min_length`, `max_length` | Length limits in characters for text values. A `string` defaults to a maximum length of 4,096 characters. |
| `choices` | The allowed values of an `enum` |
| `pattern` | A regular expression (Go syntax) that the whole value of a `regexp` parameter must match |
| `allow_dash` | Accept text values that start with `-`, and negative numbers in the positional argument. Without it, such values are rejected so the program cannot read them as options. Values routed to `env` are not affected. |

Values must be JSON strings, numbers or booleans of the declared type. The gateway does not convert between types, does not expand variables in client values, and does not pass them through a shell. Clients see a parameter's type, description, default, limits, choices and pattern, but not its destination. [`params-showcase`](../examples/apps.d/params-showcase.disabled.yml) uses every type.

### Systemd settings

The gateway reads profiles in order, then applies the app's `properties`. It skips blank lines, comments starting with `#` or `;`, and section headers. It passes each remaining setting to `systemd-run` as `--property=LINE`. Systemd checks the settings at launch. The gateway adds `KillMode=control-group` and journal output last.

For single-value settings, the last value wins. List settings such as `RestrictAddressFamilies=` accumulate. Prefix a line with `-` to remove every identical earlier line after variable substitution. A removal that matches nothing is an error. `check` lists all removals.

See [Sandbox settings](sandbox.md) for the bundled profiles.

### Variables

Use the following in `exec`, `env`, and `properties`:

| Variable | Value |
| --- | --- |
| `${HOME}`, `${UID}` | Your home directory and user ID |
| `${XDG_RUNTIME_DIR}`, `${XDG_STATE_HOME}`, `${XDG_CONFIG_HOME}` | Your XDG runtime, state, and configuration directories |
| `${CONFIG_DIR}` | The absolute path to the directory containing the loaded `config.yml` |
| `${APP_DIR}` | The app's bundle directory, for bundles only |

`exec` also accepts a leading `~`. Only `${APP_DIR}` expands in `args`. Profiles support all listed variables except `${APP_DIR}`. Unknown variable names cause an error. The gateway never expands variables in client parameters.

### Tests

A `test` block accepts `params`, `expect_exit` (default `0`), `expect_output` (a regular expression), `timeout` (default `30s`, maximum `5m`), and `running: true` for servers. `running` and `expect_exit` exclude each other.

`ai-command-gateway test [APP...]` runs the test of each named app, or of every enabled app, through systemd exactly as a client's job would run. It prints `PASS`, `FAIL` or `SKIP` (no `test` block) per app and does not need a running gateway.

### Checking apps

- `ai-command-gateway check` validates the configuration and prints warnings: executables that are missing, not executable, or replaceable by other users, apps that do not list `strict` first, removed profile lines, `env` parameters that set variables such as `PATH` or `LD_*` which change how programs load or run, disabled apps, and clients that are still granted a disabled app.
- `ai-command-gateway explain APP JSON` prints the command line (`argv`), environment and systemd properties that a run with the given parameters would use, without running anything. For example: `ai-command-gateway explain system-info '{}'`.

## App files and bundles

An app can be a single file or a folder that keeps the definition, scripts, and data together. App names must be unique and may contain letters, digits, `_`, and `-`.

| Entry in `apps.d/` | State |
| --- | --- |
| `NAME.yml` | Enabled app |
| `NAME.disabled.yml` | Disabled app |
| `NAME/NAME.yml` | Enabled bundle |
| `NAME.disabled/NAME.yml` | Disabled bundle |

To enable an app, remove `.disabled` from the file or folder name, grant the app to a client, and restart the gateway. The gateway skips disabled definitions. `check` lists disabled apps and warns about clients that still have permission to use them. Those clients get `404 app disabled`; other clients get `404 app not found`.

For example, a bundle can run a script and give it read-only access to its test data:

```yaml
# apps.d/test-api/test-api.yml
description: Test API responses against sample data
exec: ${APP_DIR}/test-api.sh
profiles: [strict]
properties: ["BindReadOnlyPaths=${APP_DIR}/fixtures"]
```

The gateway sets the `APP_DIR` environment variable but does not change the working directory. When `exec` is inside the bundle, the gateway adds `BindReadOnlyPaths` and `ExecPaths` for that file. Under `strict`, you must explicitly make any other bundle files available to the job.

You must own the bundle directory, its matching `.yml` file, the executable inside it, and all directories leading to that executable within the bundle. Group members and other users must not have write access. The executable must be a regular file. The directories cannot be symlinks. Bundle paths cannot contain `:`, whitespace, or control characters.
