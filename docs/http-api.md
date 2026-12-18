[Back to README](../README.md)

# HTTP API

Every request needs `Authorization: Bearer TOKEN`. The gateway listens on the addresses in `listen`, by default only `127.0.0.1`. To prevent DNS rebinding, it accepts only `localhost` or a numeric IP address with the listening port in the `Host` header. Host names return `403`. Responses are JSON.

`ai-command-gateway curl [APP]` prints ready-to-paste `curl` commands for these endpoints, with the token read from its file.

## Endpoints

| Request | Purpose |
| --- | --- |
| `GET /apps`, `GET /apps/{name}` | List permitted apps or inspect one app's parameters. This is the live list; a SKILL.md embeds this response (all apps) as of the last gateway start. |
| `POST /apps/{name}/run?wait=3s` | Start a job. Use `wait=0s` to return immediately or wait up to 30 seconds. |
| `GET /jobs`, `GET /jobs/{id}` | List the client's jobs or check one job. Active jobs include `memory_bytes`. |
| `GET /jobs/{id}/logs?tail=50&after=CURSOR` | Read journal output (1 to 500 entries, up to 64 KiB). |
| `POST /jobs/{id}/stop?wait=0s` | Stop a job. |
| `POST /jobs/{id}/restart` | Restart a job with the same parameters and caller details. |

[Jobs and recovery](jobs.md) describes what stop and restart do.

## Run a job

The body can be up to 256 KiB. Both keys below are optional by default. The gateway rejects unknown keys.

```json
{
  "params": {"action": "reset"},
  "caller": {"starter": "ci", "pid": 123, "description": "Restore the test phone before the first-run test"}
}
```

Parameter values must be strings, numbers, or booleans. `caller` describes who requested the job. With `require_caller: true`, the client must send `starter` (up to 64 bytes) and `description` (up to 200 bytes).

Without `wait`, the gateway waits for the configured `default_wait`. A run request returns `200` if the job finishes within the wait period or `202` if it is still active. Reaching the wait limit does not stop the job. A `202` response contains the [job's fields](#job-fields). A `200` response also contains the [log fields](#logs) for up to the last 100 journal entries, unless the journal could not be read.

## Job fields

| Field | Meaning |
| --- | --- |
| `id` | The job ID, 32 hexadecimal characters |
| `app` | The app name |
| `status` | `starting`, `running`, `stopping`, `restarting`, `finished`, `failed`, `timed_out`, `stopped`, or `lost` |
| `exit_code` | The exit code, when the job exited on its own |
| `created`, `finished` | UTC timestamps |
| `caller` | The `caller` sent with the run request |
| `replaced_by`, `restart_error` | On a restarted job: the ID of the new job, or why it did not start |
| `memory_bytes` | The current memory use of an active job |

`finished` means the job exited with code `0`. `failed` covers any other exit code, a job killed by a signal, and a launch that failed. `timed_out` means systemd ended the job for a timeout, for example the `RuntimeMaxSec=` limit in `strict`. `stopped` means the job ended after a stop or restart request. `lost` means systemd no longer knows the job's service.

## Logs

`GET /jobs/{id}/logs` returns `output` (the journal messages, one per line), `truncated`, and `cursor`. `tail` sets the number of entries, from 1 to 500 (default 50). Without `after`, you get the last entries; with `after`, the first entries after that cursor. To read only new output, pass the previous response's `cursor` as `after`. A page holds up to 64 KiB of output; `truncated` is `true` when it was cut.

## Visibility

Only the client that started a job can view, stop, or restart it. All clients permitted to run an app can see its description, defaults, patterns, and choices through `/apps`, and in the SKILL.md files the gateway writes. Keep secrets out of those fields.

## Rate limits

Each client gets `requests_per_minute` requests (default 120). Stop requests have a separate budget of the same size. After 60 failed authentications in a minute, further unauthenticated requests return `429`. Valid tokens still work.

## Errors

Errors are JSON objects such as `{"error": "app not found"}`.

| Status | Cause |
| --- | --- |
| `400` | Invalid body, parameter, `caller`, `wait`, `tail` or `after` value |
| `401` | Missing or unknown token |
| `403` | Wrong `Host` header, or a cross-origin browser request |
| `404` | `app not found`, `app disabled`, or `job not found` |
| `409` | Capacity or singleton limit reached, or a restart that is not possible |
| `413` | Request body over 256 KiB |
| `429` | Client request limit reached, or too many failed authentications |
| `503` | Free memory below `min_free_memory` or unknown, or systemd did not confirm a launch, stop, restart or log read |

When a launch or restart is not confirmed, the `503` response also contains the `job`, so you can check its status before you retry.
