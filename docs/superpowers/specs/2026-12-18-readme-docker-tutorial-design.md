# README: Docker lock-down tutorial and before/after table

## Intent

Readers should learn how to lock an app down. Teach it with one example they
can run themselves, and show near the top of the README what the gateway
replaces.

## Changes

1. Under "Why", add a short before/after table. Each row names a need, the
   usual way to allow it, why that is dangerous, and what the gateway grants
   instead. Proposed rows:
   - Control one container: mount `docker.sock` (root-equivalent: any
     container, any host mount) vs. a `start`/`stop`/`status` app for one fixed
     container.
   - Deploy or run a remote task: an SSH key or a shell (everything your user
     can do) vs. a host script that does only that task, with typed
     parameters.
   - Flash a board: pass the USB bus into the agent's container (every device
     on it) vs. a flash script with the board fixed and the firmware path
     checked by a pattern.
   The existing "Compared to" table at the bottom stays. It covers more
   approaches (sudoers, forced commands, MCP).
2. Replace "Example configuration: Android emulator" with
   "Tutorial: limit an agent to one container". It uses the shipped
   `demo-web-container` bundle. Android stays a one-line idea in Use cases.
   Steps, each saying what it takes away from the agent:
   1. Create the container yourself (one `docker run`); the agent never
      creates containers.
   2. Enable the bundle: rename `demo-web-container.disabled` to
      `demo-web-container`.
   3. The script holds the power: `run.sh` fixes the container name and the
      docker commands; the agent picks only `start`, `stop` or `status`. The
      host script uses the Docker socket, the agent never sees it.
   4. The sandbox: `strict` (no network, read-only system, no home, no
      devices) plus `unix-sockets` for the one socket connection.
   5. Grant it to the client in `apps:`, then `check`.
   6. Prove the limits before going live: `explain` with an allowed action,
      then a made-up action (`rm`) and an extra `name` parameter (both
      refused), then `test`.
   7. Restart the gateway and call it with curl: one allowed and one refused
      request.
   End with "Don't widen this": no container name as a parameter, no
   free-form arguments.

## Non-goals

No code changes and no changes to the bundle. The tutorial doesn't mention
rootful or rootless Docker.

## Constraints

Every command output in the README is copied from a real run. Any step that
can't be run here is reported to the user as unverified.

## Approaches

- Docker walkthrough (chosen): readers can run it and see each limit hold.
- Android walkthrough: rejected, readers can't run it.
- A full safe and unsafe section: dropped; the short before/after table near
  the top covers the contrast.

## Left to the builder

Exact wording, table column labels, and which outputs to shorten.
