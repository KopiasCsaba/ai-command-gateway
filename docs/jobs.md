[Back to README](../README.md)

# Jobs and recovery

Each run request starts a job: a transient systemd user service named `aicmdgateway-<port>-<id>.service`, where `<port>` is the gateway's listening port. Gateways on different ports never see or manage each other's jobs. If you change the port in `listen`, the gateway no longer sees, stops or limits jobs started under the old port, so stop running jobs first.

Systemd manages running jobs, so they keep running when the gateway restarts. On startup, the gateway finds its `aicmdgateway-<port>-*` services and restores their jobs. It keeps only the last `max_history` finished jobs in memory. That history does not survive a gateway restart.

## Limits

At most `max_running` jobs can be active at a time. A run request beyond that, or a second run of a `singleton` app while one of its jobs is active, gets `409`. With `min_free_memory` set globally or on the app, a run request gets `503` while the host's `MemAvailable` is below the threshold. The sandbox profiles set the limits of each job, for example memory and run time in `strict`.

## Stopping a job

By default, the gateway returns `202` with status `stopping`. The status becomes `stopped` when the service is gone, even if the gateway restarted in the meantime. Use `wait` to wait up to 30 seconds for a `200` response. Stopping a finished job has no effect.

## Restarting a job

The gateway returns `202` and marks the old job `restarting`. Once the old service is gone, the gateway starts a new job and records its ID in `replaced_by`, or the failure in `restart_error`. Stopping a job while it is `restarting` cancels the restart.

Only an active job can be restarted. After a gateway restart, a job whose parameters were not stored (see [Recovery data](#recovery-data)) cannot be restarted either. Both cases get `409`. If the client is no longer granted the app, the restart gets `404`.

## Recovery data

The gateway writes no job files. It stores the owner, app, creation time, caller, and request parameters in the service's `Description` as `aicmdgateway job <base64 JSON>`. Inspect it with `systemctl --user show -p Description UNIT`. The gateway does not pass this description to the job's process.

The gateway omits all request parameters from the description if they exceed about 6 KiB or include an `env` parameter, which may contain a secret. After a gateway restart, these jobs keep running, but you must submit a new run request to repeat them.

## Logging and shutdown

The gateway logs one line per request to standard output, including the time, client, operation, HTTP status, and job details. It redacts `env` parameter values. On `SIGINT` or `SIGTERM`, it gives requests up to 10 seconds to finish and leaves running jobs alone.
