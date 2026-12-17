package gw

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type boundedOutput struct {
	buf       bytes.Buffer
	truncated bool
	limit     int
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	n := min(len(p), b.limit-b.buf.Len())
	b.truncated = b.truncated || n < len(p)
	b.buf.Write(p[:n])
	return len(p), nil
}

var toolPaths sync.Map // tool name -> absolute path

// lookTool finds a helper program on the gateway's PATH once and remembers
// the absolute result, so a later PATH change cannot redirect it.
func lookTool(name string) (string, error) {
	if p, ok := toolPaths.Load(name); ok {
		return p.(string), nil
	}
	p, err := exec.LookPath(name)
	if err != nil {
		return "", err
	}
	if p, err = filepath.Abs(p); err != nil {
		return "", err
	}
	toolPaths.Store(name, p)
	return p, nil
}

func runTool(ctx context.Context, tool string, args ...string) (Output, error) {
	path, err := lookTool(tool)
	if err != nil {
		return Output{}, fmt.Errorf("%s not found in PATH: %w", tool, err)
	}
	cmd := exec.CommandContext(ctx, path, args...)
	buf, stderr := boundedOutput{limit: outputLimit}, boundedOutput{limit: outputLimit}
	if tool == "journalctl" {
		buf.limit = journalLimit
	} // JSON metadata and escaped message bytes
	cmd.Stdout = &buf
	cmd.Stderr = &stderr
	cmd.WaitDelay = time.Second
	err = cmd.Run()
	if err != nil {
		err = fmt.Errorf("%s: %w: %s", tool, err, strings.TrimSpace(stderr.buf.String()))
	}
	return Output{Text: buf.buf.String(), Truncated: buf.truncated}, err
}

// Systemd starts and inspects jobs as transient units of the user manager.
// It passes the administrator's properties on and interprets none of them.
type Systemd struct {
	prefix  string // unit name prefix, unique per listen port
	command func(context.Context, string, ...string) (Output, error)
}

// NewSystemd returns a runner that launches jobs with systemd-run --user.
// Units are named aicmdgateway-PORT-ID.service, so gateways on different
// ports never see or manage each other's jobs.
func NewSystemd(listen string) Systemd {
	_, port, _ := net.SplitHostPort(listen)
	return Systemd{prefix: "aicmdgateway-" + port + "-", command: runTool}
}

// Manager verifies that the user service manager is available.
func (s Systemd) Manager() error {
	ctx, cancel := context.WithTimeout(context.Background(), queryTimeout)
	defer cancel()
	_, err := s.command(ctx, "systemctl", "--user", "show", "--property=Version", "--value")
	if err != nil {
		return fmt.Errorf("user systemd manager unavailable: %w", err)
	}
	return nil
}

func (s Systemd) unit(id string) string { return s.prefix + id + ".service" }

// launch hands the job to systemd-run. The gateway's own properties come
// last: the job must keep logging to the journal and be killed as a group so
// that status, logs and stop work whatever a profile says.
//
// The label becomes the unit's Description: systemd keeps it for the unit's
// life and shows it with systemctl, but never passes it to the process.
func (s Systemd) Start(ctx context.Context, id string, props []string, inv Invocation, label string) error {
	if len(inv.Argv) == 0 {
		return errors.New("empty command")
	}
	// RemainAfterExit retains even an instant success until the gateway saves its
	// result. Failed units are also retained (do not use --collect).
	args := []string{"--user", "--quiet", "--unit=" + s.unit(id), "--description=" + label, "--service-type=exec", "--expand-environment=no", "--remain-after-exit"}
	for _, p := range props {
		args = append(args, "--property="+p)
	}
	args = append(args, "--property=KillMode=control-group", "--property=StandardOutput=journal",
		"--property=StandardError=journal", "--property=SyslogIdentifier="+s.unit(id))
	for _, key := range slices.Sorted(maps.Keys(inv.Env)) {
		args = append(args, "--setenv="+key+"="+inv.Env[key])
	}
	args = append(args, "--")
	_, err := s.command(ctx, "systemd-run", append(args, inv.Argv...)...)
	return err
}

func (s Systemd) Status(ctx context.Context, id string) (string, *int, error) {
	out, err := s.command(ctx, "systemctl", "--user", "show", "--no-pager", "--property=LoadState,ActiveState,SubState,ExecMainCode,ExecMainStatus,Result", s.unit(id))
	fields := map[string]string{}
	for _, line := range strings.Split(out.Text, "\n") {
		k, v, _ := strings.Cut(line, "=")
		fields[k] = v
	}
	if fields["LoadState"] == "not-found" {
		return "lost", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	var code *int
	if fields["ExecMainCode"] == "1" { // CLD_EXITED, not a signal number
		n, err := strconv.Atoi(fields["ExecMainStatus"])
		if err != nil {
			return "", nil, err
		}
		code = &n
	}
	switch fields["ActiveState"] {
	case "activating":
		return "starting", nil, nil
	case "active":
		if fields["SubState"] != "exited" {
			return "running", nil, nil
		}
	case "deactivating", "reloading":
		return "running", nil, nil
	case "failed", "inactive":
	default:
		return "", nil, errors.New("unrecognized unit state")
	}
	if fields["Result"] == "timeout" {
		return "timed_out", code, nil
	}
	if fields["ActiveState"] == "failed" || fields["Result"] != "success" || code == nil || *code != 0 {
		return "failed", code, nil
	}
	return "finished", code, nil
}

// Stop queues the stop job and returns without waiting for the unit to
// finish; the caller follows the unit's state with Status.
func (s Systemd) Stop(ctx context.Context, id string) error {
	_, err := s.command(ctx, "systemctl", "--user", "stop", "--no-block", s.unit(id))
	return err
}
func (s Systemd) Release(ctx context.Context, id string) error {
	// A failed unit is retained until reset. A successful one is active (exited).
	state, _, err := s.Status(ctx, id)
	if err != nil || state == "lost" {
		return err
	}
	if state == "failed" || state == "timed_out" {
		_, err = s.command(ctx, "systemctl", "--user", "reset-failed", s.unit(id))
		return err
	}
	// The job is over, so this blocking stop only deactivates an exited unit.
	_, err = s.command(ctx, "systemctl", "--user", "stop", s.unit(id))
	return err
}

// Recover lists the gateway's units that still exist (running, or finished
// and not yet released) with the label each was started with.
func (s Systemd) Recover(ctx context.Context) ([]Unit, error) {
	out, err := s.command(ctx, "systemctl", "--user", "list-units", "--all", "--plain", "--no-legend", "--no-pager", "--full", s.unit("*"))
	if err != nil {
		return nil, err
	}
	args := []string{"--user", "show", "--no-pager", "--property=Id,Description,ActiveState,Result"}
	for _, line := range strings.Split(out.Text, "\n") {
		for _, field := range strings.Fields(line) {
			if strings.HasPrefix(field, s.prefix) && strings.HasSuffix(field, ".service") {
				args = append(args, field)
				break
			}
		}
	}
	if len(args) == 4 {
		return nil, nil
	}
	out, err = s.command(ctx, "systemctl", args...)
	if err != nil {
		return nil, err
	}
	var units []Unit
	for _, block := range showBlocks(out.Text) {
		if id := s.unitID(block["Id"]); id != "" {
			// A unit shutting down without a timeout is being stopped (by us or
			// by someone else); it must not come back as an ordinary running job.
			stopping := block["ActiveState"] == "deactivating" && block["Result"] != "timeout"
			units = append(units, Unit{ID: id, Label: block["Description"], Stopping: stopping})
		}
	}
	return units, nil
}

// Memory reports MemoryCurrent for the given jobs with a single manager call.
func (s Systemd) Memory(ctx context.Context, ids []string) (map[string]uint64, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	args := []string{"--user", "show", "--no-pager", "--property=Id,MemoryCurrent"}
	for _, id := range ids {
		args = append(args, s.unit(id))
	}
	out, err := s.command(ctx, "systemctl", args...)
	if err != nil {
		return nil, err
	}
	return s.parseMemory(out.Text), nil
}

func (s Systemd) unitID(name string) string {
	if !strings.HasPrefix(name, s.prefix) {
		return ""
	}
	return strings.TrimSuffix(strings.TrimPrefix(name, s.prefix), ".service")
}

// showBlocks splits "systemctl show" output of several units: one block of
// Key=Value lines per unit, separated by blank lines.
func showBlocks(text string) []map[string]string {
	var blocks []map[string]string
	for _, block := range strings.Split(text, "\n\n") {
		fields := map[string]string{}
		for _, line := range strings.Split(block, "\n") {
			if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
				fields[k] = v
			}
		}
		if len(fields) > 0 {
			blocks = append(blocks, fields)
		}
	}
	return blocks
}

// parseMemory reads MemoryCurrent per unit from "systemctl show" blocks.
// "[not set]" and the all-ones "unlimited" marker are skipped.
func (s Systemd) parseMemory(text string) map[string]uint64 {
	result := map[string]uint64{}
	for _, block := range showBlocks(text) {
		n, err := strconv.ParseUint(block["MemoryCurrent"], 10, 64)
		if id := s.unitID(block["Id"]); id != "" && err == nil && n != math.MaxUint64 {
			result[id] = n
		}
	}
	return result
}

// Short-lived processes can leave stdout entries without _SYSTEMD_USER_UNIT.
// Match the job's stream identifier only with journald's trusted UID and
// transport fields, never a message prefix or a generic program name.
// SYSLOG_IDENTIFIER itself is sender-supplied, so other processes of the same
// UID can add lines to a job's output. Accepted: journald trusts the unit name
// in the stream header only from root, and such a process can already do worse.
func (s Systemd) stdoutMatch(id string) []string {
	return []string{"_UID=" + strconv.Itoa(os.Getuid()), "_TRANSPORT=stdout", "SYSLOG_IDENTIFIER=" + s.unit(id)}
}

// Journal cursors contain semicolons. Keep the opaque value URL-safe; a cursor
// only changes the starting point, never the job selectors.
func (s Systemd) Logs(ctx context.Context, id string, tail int, after string) (Output, error) {
	args := []string{"--user", "--quiet", "--no-pager", "--output=json", "--output-fields=MESSAGE", "--all"}
	lines := strconv.Itoa(tail)
	if after != "" {
		cursor, err := base64.RawURLEncoding.DecodeString(after)
		if err != nil || len(cursor) > 1024 || len(cursor) == 0 || strings.ContainsAny(string(cursor), "\x00\r\n") {
			return Output{}, errInvalidCursor
		}
		args = append(args, "--after-cursor="+string(cursor))
		lines = "+" + lines // earliest N after cursor, not the most recent N
	}
	// One OR query preserves journal ordering and cursor pagination, including
	// older units that predate the job-specific SyslogIdentifier.
	args = append(args, "--lines="+lines, "_SYSTEMD_USER_UNIT="+s.unit(id), "+")
	args = append(args, s.stdoutMatch(id)...)
	raw, err := s.command(ctx, "journalctl", args...)
	if err != nil {
		return Output{}, err
	}
	return journalPage(raw, after)
}

func journalPage(raw Output, after string) (Output, error) {
	page := Output{Cursor: after, Truncated: raw.Truncated}
	var text strings.Builder
	for raw.Text != "" {
		line, rest, complete := strings.Cut(raw.Text, "\n")
		if !complete && raw.Truncated && text.Len() > 0 {
			break
		}
		raw.Text = rest
		var entry struct {
			Cursor  string          `json:"__CURSOR"`
			Message json.RawMessage `json:"MESSAGE"`
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil || entry.Cursor == "" {
			return Output{}, errors.New("invalid or oversized journal entry")
		}
		var message string
		if len(entry.Message) != 0 && entry.Message[0] == '[' {
			// journalctl encodes non-printable messages as arrays of bytes.
			var b []byte
			if err := json.Unmarshal(entry.Message, &b); err != nil {
				return Output{}, err
			}
			message = string(b)
		} else if len(entry.Message) != 0 {
			if err := json.Unmarshal(entry.Message, &message); err != nil {
				return Output{}, err
			}
		}
		message += "\n"
		if text.Len()+len(message) > outputLimit {
			page.Truncated = true
			if text.Len() != 0 {
				break // resume at this record, not past it
			}
			message = message[:outputLimit] // a single oversized message must still advance
		}
		text.WriteString(message)
		page.Cursor = base64.RawURLEncoding.EncodeToString([]byte(entry.Cursor))
	}
	page.Text = text.String()
	return page, nil
}
