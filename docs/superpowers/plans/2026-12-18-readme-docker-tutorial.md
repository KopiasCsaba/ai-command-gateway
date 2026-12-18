# README Docker Tutorial Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Teach readers how to lock an app down with a runnable Docker walkthrough, and show near the top of the README what the gateway replaces.

**Architecture:** README-only change. A before/after table goes under "## Why". The "### Example configuration: Android emulator" section becomes "### Tutorial: limit an agent to one container", built on the shipped bundle `examples/apps.d/demo-web-container.disabled/`.

**Tech Stack:** Markdown; the `ai-command-gateway` binary to capture real outputs.

**Spec:** `docs/superpowers/specs/2026-12-18-readme-docker-tutorial-design.md`

## Global Constraints

- No code changes and no changes to the bundle files.
- Don't mention rootful or rootless Docker in the tutorial.
- Every command output shown in the README is real. These outputs were captured on 2026-12-18 with the current binary:
  - `explain demo-web-container '{"action":"stop"}'` → `argv` is `["<APP_DIR>/run.sh", "stop"]`; the properties include `PrivateNetwork=yes`, `ProtectHome=tmpfs`, `PrivateDevices=yes`, `RestrictAddressFamilies=AF_UNIX`, `MemoryMax=256M`, `RuntimeMaxSec=60s`.
  - `explain demo-web-container '{"action":"rm"}'` → stderr `ai-command-gateway: invalid parameter action`, exit 1.
  - `explain demo-web-container '{"action":"stop","name":"db"}'` → stderr `ai-command-gateway: unknown parameter`, exit 1.
  - Over HTTP the same errors are `400` with `{"error":"invalid parameter action"}` / `{"error":"unknown parameter"}` (`internal/gw/http.go:213-217`).
- The container has no systemd user manager, so `ai-command-gateway test`, `serve`, and the `curl` runs can't be executed here. Show them without a success output the run didn't produce, and report them as unverified.
- Style: match the README's voice (short declarative sentences, no marketing words). Default port is 8765, the config dir is `~/.config/ai-command-gateway`.

## Review Focus

1. A reader on a fresh install: the bundle sits under `~/.config/ai-command-gateway/apps.d/demo-web-container.disabled/` after `init`. Every path in the tutorial must match that.
2. A reader who skips creating the container: `status` prints `missing`. Say so, so they aren't confused.
3. Anchors: other docs or README parts linking to the old Android heading break when it's renamed. `grep -rn "android" README.md docs/` must show no dangling links.
4. The before/after rows must be true for this gateway (no root, user systemd). No row may promise something the gateway can't do.
5. The "Compared to" table at the bottom stays, and the new table must not contradict it (Docker socket = root-equivalent in both).

---

### Task 1: Before/after table under "Why"

**Files:**
- Modify: `README.md` (section "## Why", lines ~20-22)

**Interfaces:**
- Produces: a table with columns `Need | Usual way | Risk | With the gateway`.

- [ ] **Step 1:** Add, after the "## Why" paragraph, the table with these three rows (the wording can be tightened):
  - Control one container | mount `docker.sock` | root-equivalent: any container, any host mount | `start`/`stop`/`status` for one fixed container
  - Run a deploy or remote task | SSH key or shell | everything your user can do | a script that does only that task, with typed parameters
  - Flash a board | pass the USB bus into the container | every device on the bus | a flash script with the board fixed and the firmware path checked by a pattern
  Add one line under the table linking the Docker row to the tutorial anchor `#tutorial-limit-an-agent-to-one-container`.
- [ ] **Step 2:** Verify that `grep -n "Tutorial: limit an agent to one container" README.md` matches once after Task 2, and that the Docker row's risk wording agrees with the "Compared to" row "Control of the host's containers, often root-equivalent".
- [ ] **Step 3:** Commit `docs: add before/after table to README`.

### Task 2: Docker tutorial replaces the Android example

**Files:**
- Modify: `README.md` (section "### Example configuration: Android emulator" through "Use the `stop` action to shut the phone down.")
- Read only: `examples/apps.d/demo-web-container.disabled/demo-web-container.yml`, `run.sh`, `examples/profiles.d/strict.conf`, `unix-sockets.conf`

**Interfaces:**
- Consumes: the anchor named in Task 1.

- [ ] **Step 1:** Replace the Android section with `### Tutorial: limit an agent to one container`. Use one numbered step per limit, each saying what it takes away from the agent:
  1. Create the container yourself (the `docker run` line from the bundle's header comment). The agent never creates containers.
  2. Enable the bundle: `mv ~/.config/ai-command-gateway/apps.d/demo-web-container.disabled ~/.config/ai-command-gateway/apps.d/demo-web-container`.
  3. The script holds the power: show `run.sh`'s `case` block (verbatim from the file). The container name and the docker commands are fixed; the agent picks only the `action` enum. The host script uses the Docker socket, and the agent never sees it.
  4. The sandbox: `profiles: [strict, unix-sockets]`. `strict` means no network, a read-only system, an empty home, no devices, and 256M/60s limits. `unix-sockets` allows only AF_UNIX, which is what reaching the Docker socket needs.
  5. Grant it: add `demo-web-container` to the client's `apps:` list, then run `ai-command-gateway check`.
  6. Prove the limits: the three `explain` runs with the outputs from Global Constraints, then `ai-command-gateway test demo-web-container` (no output shown).
  7. Restart the gateway and call it with curl. The allowed request uses `{"params":{"action":"status"}}` (no output shown). The refused one uses `{"params":{"action":"rm"}}` and shows `400 {"error":"invalid parameter action"}`. Note that `status` prints `missing` if step 1 was skipped.
  End with a short "Don't widen this" paragraph: no container name as a parameter and no free-form arguments, because the fixed script and the enum are what keep the socket safe.
- [ ] **Step 2:** In "## Use cases", keep the Android idea in the "Manage test environments" bullet. It's already there, so check that it stays unchanged.
- [ ] **Step 3:** Run `grep -rn -i "android-emulator\|android emulator\|#example-configuration" README.md docs/`. Expected: only the Use cases bullet mentions Android, and no links point to the removed heading.
- [ ] **Step 4:** Run the tutorial's commands against a scratch config (`ai-command-gateway --config <scratch> init`, rename the bundle, edit `apps:`, `check`, the three `explain` runs). Expected: the outputs match what the README shows.
- [ ] **Step 5:** Commit `docs: replace Android example with a Docker lock-down tutorial`.
