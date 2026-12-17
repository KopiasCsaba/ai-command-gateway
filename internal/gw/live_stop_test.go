//go:build live

package gw

import (
	"context"
	"errors"
	"flag"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Independently opened locks identify live processes across PID namespaces.
// The host keeps gate locked until after the stop assertions. Releasing it
// also lets both probes exit normally if setup or the stop operation fails.
func lockProbeFile(t *testing.T, dir, name string, mode int) *os.File {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	if err := syscall.Flock(int(f.Fd()), mode); err != nil {
		t.Fatal(err)
	}
	return f
}

func stopProbeArgs(dir, role string) []string {
	return []string{"-test.run=^TestStopTreeProbe$", "--", "stop-probe", dir, role}
}

func TestStopTreeProbe(t *testing.T) {
	if flag.Arg(0) != "stop-probe" {
		// Local control: prove both processes reach the blocked state, then
		// release them without requiring a systemd user session.
		inv, gate := stopFixture(t)
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, inv.Argv[0], inv.Argv[1:]...)
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() {
			gate.Close()
			if err := cmd.Wait(); err != nil {
				t.Error(err)
			}
		}()
		waitStopTree(t, filepath.Dir(gate.Name()))
		return
	}
	dir, role := flag.Arg(1), flag.Arg(2)
	if role != "parent" && role != "child" {
		t.Fatalf("unknown stop probe role %q", role)
	}
	signal.Ignore(syscall.SIGTERM)
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	lockProbeFile(t, dir, role, syscall.LOCK_SH)
	if role == "parent" {
		child := exec.Command(os.Args[0], stopProbeArgs(dir, "child")...)
		child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := child.Wait(); err != nil {
				t.Error(err)
			}
		}()
	}
	lockProbeFile(t, dir, "gate", syscall.LOCK_SH)
}

func stopFixture(t *testing.T) (Invocation, *os.File) {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"parent", "child", "gate"} {
		put(t, dir, name, "")
	}
	gate := lockProbeFile(t, dir, "gate", syscall.LOCK_EX)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return Invocation{Argv: append([]string{exe}, stopProbeArgs(dir, "parent")...)}, gate
}

func probeAlive(t *testing.T, dir, role string) bool {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, role))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return true
	}
	if err != nil {
		t.Fatal(err)
	}
	return false
}

func waitStopTree(t *testing.T, dir string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for !probeAlive(t, dir, "parent") || !probeAlive(t, dir, "child") {
		select {
		case <-ctx.Done():
			t.Fatal("SIGTERM-resistant parent and detached child did not become ready")
		case <-tick.C:
		}
	}
}

func TestLiveSystemdForcedStop(t *testing.T) {
	s := NewSystemd("127.0.0.1:1")
	store := mustOpenJobs(t, s, 1, 2)
	inv, gate := stopFixture(t)
	dir := filepath.Dir(gate.Name())
	// The gateway imposes no stop timeout of its own; the profile owns it, as in real use.
	base := installation(t)
	put(t, base, "profiles.d/stop.conf", "[Service]\nTimeoutStopSec=2s\n")
	put(t, base, "apps.d/tree.yml", "description: Stop probe\nexec: /usr/bin/true\nprofiles: [stop]\n")
	cfg, err := LoadConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	job, err := store.Run("alice", "tree", cfg.Apps["tree"], inv, RunRequest{})
	if job.ID != "" {
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
			defer cancel()
			if err := s.Release(ctx, job.ID); err != nil {
				t.Error(err)
			}
		})
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("stop probe: %s", unit(job.ID))
	waitStopTree(t, dir)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	group, err := s.command(ctx, "systemctl", "--user", "show", "--property=ControlGroup", "--value", unit(job.ID))
	path := strings.TrimSpace(group.Text)
	if err != nil || filepath.Base(path) != unit(job.ID) {
		t.Fatalf("unit cgroup: %q, %v", path, err)
	}
	events := filepath.Join("/sys/fs/cgroup", path, "cgroup.events")
	if data, err := os.ReadFile(events); err != nil || !strings.Contains(string(data), "populated 1\n") {
		t.Fatalf("expected populated unit cgroup: %s %v", data, err)
	}
	stopped, err := store.Stop("alice", job.ID)
	if err != nil || stopped.Status != "stopping" {
		t.Fatalf("stop: %+v, %v", stopped, err)
	}
	waitLiveUnit(t, s, job.ID, "ended")
	store.Refresh()
	checkJobState(t, store, job.ID, "stopped")
	for _, role := range []string{"parent", "child"} {
		if probeAlive(t, dir, role) {
			t.Errorf("%s survived stop", role)
		}
	}
	if data, err := os.ReadFile(events); !errors.Is(err, os.ErrNotExist) && (err != nil || !strings.Contains(string(data), "populated 0\n")) {
		t.Errorf("unit cgroup not empty after stop: %s %v", data, err)
	}
}
