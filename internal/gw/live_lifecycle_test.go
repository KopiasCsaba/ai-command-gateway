//go:build live

package gw

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestLiveSystemdLifecycle(t *testing.T) {
	s := NewSystemd("127.0.0.1:1")
	base := installation(t)
	put(t, base, "profiles.d/default.conf", "[Service]\nRuntimeMaxSec=60s\nTimeoutStopSec=2s\n")
	put(t, base, "profiles.d/short.conf", "[Service]\nRuntimeMaxSec=2s\nTimeoutStopSec=2s\n")
	for _, profile := range []string{"default", "short"} {
		put(t, base, "apps.d/follower-"+profile+".yml", "description: Follow\nexec: /usr/bin/tail\nsingleton: true\nprofiles: ["+profile+"]\n")
	}
	cfg, err := LoadConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	// Leave a second slot free so only the singleton can reject the duplicate.
	store := mustOpenJobs(t, s, 2, 2)
	run := func(owner, profile string) (Job, error) {
		app := cfg.Apps["follower-"+profile]
		inv := Invocation{Argv: []string{"/usr/bin/tail", "--verbose", "--follow", "/dev/null"}}
		job, err := store.Run(owner, "follower", app, inv, RunRequest{})
		// Even a failed launch or an unexpected duplicate may have reached systemd.
		if job.ID != "" {
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
				defer cancel()
				if err := s.Release(ctx, job.ID); err != nil {
					t.Errorf("release %s: %v", job.ID, err)
				}
			})
		}
		return job, err
	}

	job, err := run("alice", "default")
	if err != nil {
		t.Fatal(err)
	}
	waitLiveUnit(t, s, job.ID, "running")
	store = mustOpenJobs(t, s, 2, 2)
	checkJobState(t, store, job.ID, "running")
	if _, err := run("bob", "default"); !errors.Is(err, ErrBusy) {
		t.Fatalf("singleton after reopen: got %v, want ErrBusy", err)
	}
	stopped, err := store.Stop("alice", job.ID)
	if err != nil || stopped.Status != "stopping" {
		t.Fatalf("stop: %+v, %v", stopped, err)
	}
	waitLiveUnit(t, s, job.ID, "lost")
	store.Refresh()
	if got := checkJobState(t, store, job.ID, "stopped"); got.ExitCode != nil {
		t.Fatalf("stopped job has exit code: %+v", got)
	}

	// The slot is free again. Let the manager enforce the shorter runtime limit.
	next, err := run("alice", "short")
	if err != nil {
		t.Fatal(err)
	}
	waitLiveUnit(t, s, next.ID, "timed_out")
	store.Refresh()
	checkJobState(t, store, next.ID, "timed_out")
	waitLiveUnit(t, s, next.ID, "lost")
}

func waitLiveUnit(t *testing.T, s Systemd, id, want string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		state, _, err := s.Status(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		// "ended" accepts any terminal state: a unit killed after TimeoutStopSec
		// is kept as failed (timed_out) until reset, not removed.
		if want == "ended" && !Active(state) {
			return
		}
		if state == want {
			if want != "running" {
				return
			}
			// The unit can report running before tail has written its header.
			out, err := s.Logs(ctx, id, 10, "")
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out.Text, "==> /dev/null <==") {
				return
			}
		} else if !Active(state) && want != "lost" && want != "ended" {
			t.Fatalf("%s: unexpected %s, want %s", unit(id), state, want)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("%s: waiting for %s (last state %s): %v", unit(id), want, state, ctx.Err())
		case <-tick.C:
		}
	}
}
