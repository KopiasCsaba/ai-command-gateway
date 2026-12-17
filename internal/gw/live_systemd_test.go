//go:build live

package gw

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

// This suite requires a real user manager and journal.
func TestLiveSystemd(t *testing.T) {
	s := NewSystemd("127.0.0.1:1")
	if err := s.Manager(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	id := "test-" + rand.Text()
	marker := "literal-$HOME-" + rand.Text()
	inv := Invocation{
		Argv: []string{"/bin/sh", "-c", `test "$LABEL" = "$1" && printf '%s\n' "$1" && test "$2" = '--property=Unused'`, "test", marker, "--property=Unused"},
		Env:  map[string]string{"LABEL": marker},
	}
	label := meta{"alice", "probe", time.Now().UTC(), &Caller{Starter: "live test"}, map[string]json.RawMessage{"n": json.RawMessage("1")}}.label()
	if err := s.Start(ctx, id, []string{"MemoryMax=256M", "PrivateTmp=yes"}, inv, label); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := s.Release(ctx, id); err != nil {
			t.Error(err)
		}
	}()
	// The label comes back from the manager, for recovery after a gateway restart.
	units, err := s.Recover(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(units, Unit{ID: id, Label: label}) {
		t.Fatalf("label of %s not recovered: %v", id, units)
	}
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-tick.C:
			status, code, err := s.Status(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if Active(status) {
				continue
			}
			if status != "finished" || code == nil || *code != 0 {
				t.Fatalf("unexpected result %s %v", status, code)
			}
			attempts, err := waitJournalMarker(ctx, s, id, marker)
			if err != nil {
				t.Fatalf("%s: expected journal line %q after %d reads: %v", unit(id), marker, attempts, err)
			}
			// Prove the stream match works even when the journal happens to
			// include unit metadata on this run. No unit-name alternative here.
			args := append([]string{"--user", "--quiet", "--no-pager", "--output=cat", "--lines=10"}, s.stdoutMatch(id)...)
			stream, err := s.command(ctx, "journalctl", args...)
			if err != nil || !slices.Contains(strings.Split(stream.Text, "\n"), marker) {
				t.Fatalf("%s: missing marker %q using only the tagged stdout stream: %v", unit(id), marker, err)
			}
			other, err := s.Logs(ctx, "test-"+rand.Text(), 10, "")
			if err != nil || other.Text != "" {
				t.Fatalf("unrelated job query returned %d bytes: %v", len(other.Text), err)
			}
			return
		}
	}
}
