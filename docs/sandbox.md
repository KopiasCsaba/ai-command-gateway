[Back to README](../README.md)

# Sandbox settings

> [!IMPORTANT]
> **Sandboxing is explicit.** The gateway does not add `strict` automatically. Without a profile or equivalent settings, a command runs with your normal user permissions. Start with `strict` and grant only the extra access the command needs.

Each job runs as a temporary service under your user's systemd manager. A **profile** is a file of systemd settings in `profiles.d/` that you can reuse across apps. The gateway passes those settings to systemd. It does not evaluate whether they give a command more access than it needs. [Systemd settings](apps.md#systemd-settings) describes how profiles and an app's `properties` combine.

The bundled [`strict` profile](../examples/profiles.d/strict.conf) gives a job a read-only view of system programs and libraries, a private temporary directory, and a private process list. It hides your personal files and runtime sockets, blocks network and host device access, restricts system calls, and limits memory, run time, tasks, file size, and open files.

List `strict` first, then add [profiles](../examples/profiles.d) for the access a command needs. For example, `profiles: [strict, gpu]` lets a tool query the GPU without enabling network access. `check` warns about every app that does not list `strict` first.

| Profile | What it adds or changes |
| --- | --- |
| [`network`](../examples/profiles.d/network.conf) | Host networking, IP sockets, name resolution, and TLS certificates |
| [`unix-sockets`](../examples/profiles.d/unix-sockets.conf) | Unix domain sockets |
| [`gpu`](../examples/profiles.d/gpu.conf) | GPU device access. Adjust the device rules for your hardware. |
| [`state`](../examples/profiles.d/state.conf) | Storage that persists between runs |
| [`long-running`](../examples/profiles.d/long-running.conf) | Longer run time for services |
| [`jit`](../examples/profiles.d/jit.conf) | Writable and executable memory for just-in-time compilation |
| [`nested-sandbox`](../examples/profiles.d/nested-sandbox.conf) | Permissions for tools such as bubblewrap to create another sandbox |

## Older systemd versions

Before systemd 257, `PrivatePIDs=yes` prevents jobs from starting. To remove that setting, add `-PrivatePIDs=yes` to each affected app's `properties` list. **This lets the job see and send signals to your other processes.** On systemd 255, `ProtectProc=` and `ProcSubset=` have no effect on user services.

## More examples

`init` installs the [example apps](../examples/apps.d) and profiles from the binary. All apps except `system-info` start disabled. Review an app's settings before [enabling it](apps.md#app-files-and-bundles) and granting it to a client.

| Example | What it demonstrates |
| --- | --- |
| [`gpu-info`](../examples/apps.d/gpu-info.disabled.yml) | List NVIDIA GPUs with a fixed command and no client arguments. |
| [`file-tool`](../examples/apps.d/file-tool.disabled.yml) | Accept a filename that matches a pattern and share a single host folder. |
| [`http-fetch`](../examples/apps.d/http-fetch.disabled.yml) | Give a command network access. |
| [`params-showcase`](../examples/apps.d/params-showcase.disabled.yml) | Use every supported parameter type. |
| [`state-demo`](../examples/apps.d/state-demo.disabled.yml) | Keep data between runs. |
| [`local-server`](../examples/apps.d/local-server.disabled.yml) | Allow only one instance of a server at a time. |
| [`static-site`](../examples/apps.d/static-site.disabled/static-site.yml) | Serve a bundle's `www/` folder with Python's HTTP server. |
| [`demo-web-container`](../examples/apps.d/demo-web-container.disabled/demo-web-container.yml) | Start, stop or check one fixed Docker container through the Docker socket. The job gets root-equivalent access; only the fixed script and action enum limit it. |

Two examples deliberately allow **arbitrary Bash scripts**. Enable them only for clients you trust with that access. [`shell-strict`](../examples/apps.d/shell-strict.disabled.yml) uses `strict` and needs systemd 257+. [`shell-bwrap`](../examples/apps.d/shell-bwrap.disabled.yml) uses bubblewrap to provide a private process list on systemd 255. Its `nested-sandbox` profile allows namespaces and mount operations and disables `ProtectKernelTunables`, `ProtectKernelLogs`, and `ProtectHostname` so bubblewrap can mount its own `/proc`.
