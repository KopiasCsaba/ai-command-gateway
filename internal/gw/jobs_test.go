package gw

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

type jobTestRunner struct {
	Runner
	mu                                       sync.Mutex
	ended                                    map[string]bool
	starts, stops, releases                  atomic.Int32
	onStart, onStop, onRelease               func(string)
	startErr, stopErr, statusErr, releaseErr error
	state                                    string
	code                                     *int
	units                                    []Unit // started and not yet released, as systemd would list them
	lastInv                                  Invocation
}

func (r *jobTestRunner) Start(ctx context.Context, id string, props []string, inv Invocation, label string) error {
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("unbounded launch")
	}
	r.starts.Add(1)
	r.mu.Lock()
	r.units = append(r.units, Unit{ID: id, Label: label})
	r.lastInv = inv
	r.mu.Unlock()
	if r.onStart != nil {
		r.onStart(id)
	}
	return r.startErr
}

func (r *jobTestRunner) Status(_ context.Context, id string) (string, *int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ended[id] {
		return "lost", nil, nil
	}
	return r.state, r.code, r.statusErr
}

// end makes the unit of one job disappear, as when systemd finishes a stop.
func (r *jobTestRunner) end(id string) {
	r.mu.Lock()
	if r.ended == nil {
		r.ended = map[string]bool{}
	}
	r.ended[id] = true
	r.mu.Unlock()
}

func (r *jobTestRunner) isEnded(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ended[id]
}

func (r *jobTestRunner) set(state string) {
	r.mu.Lock()
	r.state = state
	r.mu.Unlock()
}

func (r *jobTestRunner) Stop(ctx context.Context, id string) error {
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("unbounded stop")
	}
	r.stops.Add(1)
	if r.onStop != nil {
		r.onStop(id)
	}
	return r.stopErr
}

func (r *jobTestRunner) Release(_ context.Context, id string) error {
	r.releases.Add(1)
	if r.onRelease != nil {
		r.onRelease(id)
	}
	if r.releaseErr == nil {
		r.mu.Lock()
		r.units = slices.DeleteFunc(r.units, func(u Unit) bool { return u.ID == id })
		r.mu.Unlock()
	}
	return r.releaseErr
}

func (r *jobTestRunner) Recover(context.Context) ([]Unit, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.units), nil
}

func mustStartJob(t *testing.T, s *Jobs, app string) Job {
	t.Helper()
	job, err := s.Run("alice", app, &App{}, Invocation{Argv: []string{"private-value"}}, RunRequest{})
	if err != nil || job.Status != "running" {
		t.Fatalf("Run: %+v, %v", job, err)
	}
	return job
}

func checkJobState(t *testing.T, s *Jobs, id, want string) Job {
	t.Helper()
	job, err := s.Get("alice", id)
	if err != nil || job.Status != want {
		t.Fatalf("Get: %+v, %v; want %s", job, err, want)
	}
	return job
}

func TestJobsRestartAndOwnership(t *testing.T) {
	r := &jobTestRunner{state: "running"}
	s := mustOpenJobs(t, r, 2, 1)
	job := mustStartJob(t, s, "build")
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(job.ID) {
		t.Fatal(job.ID)
	}
	// A gateway restart recovers the active job from the runner.
	s = mustOpenJobs(t, r, 2, 1)
	got := checkJobState(t, s, job.ID, "running")
	if got != job {
		t.Fatalf("changed at restart: %+v != %+v", got, job)
	}
	if _, err := s.Get("bob", job.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := s.Stop("bob", job.ID); !errors.Is(err, ErrNotFound) || r.stops.Load() != 0 {
		t.Fatal(err)
	}
	if list := s.List("bob"); len(list) != 0 {
		t.Fatal(list)
	}
	if _, err := s.Run("bob", job.App, &App{Singleton: true}, Invocation{}, RunRequest{}); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}

	code := 7
	r.state, r.code, r.releaseErr = "failed", &code, errors.New("manager unavailable")
	r.onRelease = func(id string) {
		if rec, err := s.Get("alice", id); err != nil || rec.Status != "failed" || rec.ExitCode == nil || *rec.ExitCode != 7 {
			t.Errorf("release before the result was recorded: %+v, %v", rec, err)
		}
	}
	s.Refresh()
	code = 10
	got = checkJobState(t, s, job.ID, "failed")
	if got.ExitCode == nil || *got.ExitCode != 7 {
		t.Fatal(got)
	}
	*got.ExitCode = 20
	if *checkJobState(t, s, job.ID, "failed").ExitCode != 7 {
		t.Fatal("shared exit code")
	}
	r.state, r.releaseErr = "lost", nil
	s.Refresh()
	checkJobState(t, s, job.ID, "failed")
	if r.releases.Load() != 2 {
		t.Fatal("cleanup was not retried")
	}
}

func TestJobsConcurrentReservationsAndStop(t *testing.T) {
	started, proceed := make(chan string, 1), make(chan struct{})
	r := &jobTestRunner{state: "lost", onStart: func(id string) { started <- id; <-proceed }}
	s := mustOpenJobs(t, r, 2, 2)
	done := make(chan error, 1)
	go func() {
		_, err := s.Run("alice", "build", &App{Singleton: true}, Invocation{}, RunRequest{})
		done <- err
	}()
	id := <-started
	s.Refresh()
	checkJobState(t, s, id, "starting")
	if _, err := s.Run("bob", "build", &App{Singleton: true}, Invocation{}, RunRequest{}); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
	close(proceed)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	r.onStart = nil
	r.state = "running"
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			if _, err := s.Run("bob", "other", &App{}, Invocation{}, RunRequest{}); err != nil && !errors.Is(err, ErrBusy) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if r.starts.Load() != 2 {
		t.Fatalf("starts %d", r.starts.Load())
	}
	for range 16 {
		wg.Go(func() {
			s.Refresh()
			s.List("alice")
			job, err := s.Stop("alice", id)
			if err != nil || job.Status != "stopping" {
				t.Error(job, err)
			}
		})
	}
	wg.Wait()
	if r.stops.Load() != 1 || r.releases.Load() != 0 {
		t.Fatal("duplicate stop, or release before the unit is gone")
	}
	r.end(id)
	s.Refresh()
	s.Refresh()
	checkJobState(t, s, id, "stopped")
	if r.stops.Load() != 1 || r.releases.Load() != 1 {
		t.Fatal("duplicate stop or release")
	}
}

func TestJobsBoundedHistory(t *testing.T) {
	r := &jobTestRunner{state: "running"}
	s := mustOpenJobs(t, r, 2, 2)
	live := mustStartJob(t, s, "live")
	var latest Job
	for range 4 {
		latest = mustStartJob(t, s, "short")
		if _, err := s.Stop("alice", latest.ID); err != nil {
			t.Fatal(err)
		}
		r.end(latest.ID)
		s.Refresh()
	}
	if list := s.List("alice"); len(list) != 3 || list[0].ID != latest.ID {
		t.Fatal(list)
	}
	// Finished jobs are remembered in memory only; the live one is recovered.
	s = mustOpenJobs(t, r, 2, 1)
	if list := s.List("alice"); len(list) != 1 || list[0].ID != live.ID {
		t.Fatal(list)
	}
}

func TestJobsLaunchAndStatusFailures(t *testing.T) {
	r := &jobTestRunner{state: "lost", startErr: errors.New("launch failed")}
	s := mustOpenJobs(t, r, 1, 4)
	job, err := s.Run("alice", "build", &App{}, Invocation{}, RunRequest{})
	if !errors.Is(err, r.startErr) || job.Status != "failed" {
		t.Fatal(job, err)
	}
	r.statusErr = errors.New("status unavailable")
	job, err = s.Run("alice", "build", &App{}, Invocation{}, RunRequest{})
	if !errors.Is(err, r.startErr) || job.Status != "starting" {
		t.Fatal(job, err)
	}
	s.Refresh()
	if _, err := s.Run("alice", "build", &App{}, Invocation{}, RunRequest{}); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
	r.state, r.statusErr, r.startErr = "running", nil, nil
	s.Refresh()
	checkJobState(t, s, job.ID, "running")
	r.stopErr = errors.New("stop failed")
	if got, err := s.Stop("alice", job.ID); !errors.Is(err, r.stopErr) || got.StopRequested {
		t.Fatal(got, err)
	}
	for _, state := range []string{"lost", "timed_out", "finished"} {
		if state != "lost" {
			job = mustStartJob(t, s, "build")
		}
		r.state = state
		s.Refresh()
		checkJobState(t, s, job.ID, state)
	}
}

func TestStopPreservesAlreadyCompletedResult(t *testing.T) {
	r := &jobTestRunner{state: "failed", code: new(42)}
	s := mustOpenJobs(t, r, 1, 1)
	job := mustStartJob(t, s, "build")
	got, err := s.Stop("alice", job.ID)
	if err != nil || got.Status != "failed" || got.ExitCode == nil || *got.ExitCode != 42 || r.stops.Load() != 0 {
		t.Fatalf("overwrote a completed job: %+v %v", got, err)
	}
}

func TestRecoveredJobs(t *testing.T) {
	r := &jobTestRunner{state: "running"}
	app := &App{Exec: "srv", Params: map[string]Param{"n": {Type: "int", Flag: "-n"}}}
	caller := &Caller{Starter: "agent", PID: 5, Description: "why"}
	s := mustOpenJobs(t, r, 3, 5)
	params := map[string]json.RawMessage{"n": json.RawMessage("3")}
	first, err := s.Run("alice", "srv", app, Invocation{Argv: []string{"srv", "-n", "3"}}, RunRequest{Params: params, Caller: caller})
	if err != nil {
		t.Fatal(err)
	}
	// Units that are not ours, or whose label is unreadable, are ignored.
	r.units = append(r.units, Unit{ID: strings.Repeat("a", 32), Label: "something else"}, Unit{ID: "not-a-job-id", Label: r.units[0].Label})
	s = mustOpenJobs(t, r, 3, 5)
	got := checkJobState(t, s, first.ID, "running")
	if got.App != "srv" || got.Owner != "alice" || !got.Created.Equal(first.Created) || got.Caller == nil || *got.Caller != *caller {
		t.Fatalf("recovered %+v from %+v", got, first)
	}
	if len(s.List("alice")) != 1 {
		t.Fatal("foreign units adopted", s.List("alice"))
	}
	// Restart rebuilds the command line from the stored parameters.
	if got, err := s.Restart("alice", first.ID, app); err != nil || got.Status != "restarting" {
		t.Fatal(got, err)
	}
	r.end(first.ID)
	s.Refresh()
	old := checkJobState(t, s, first.ID, "stopped")
	if old.ReplacedBy == "" || old.RestartError != "" || !slices.Equal(r.lastInv.Argv, []string{"srv", "-n", "3"}) {
		t.Fatalf("%+v %q", old, r.lastInv.Argv)
	}
	if next := checkJobState(t, s, old.ReplacedBy, "running"); next.Caller == nil || next.Caller.Description != "why" {
		t.Fatalf("%+v", next)
	}
}

func TestStoppingJobSurvivesGatewayRestart(t *testing.T) {
	r := &jobTestRunner{state: "running"}
	s := mustOpenJobs(t, r, 3, 5)
	job := mustStartJob(t, s, "srv")
	// systemd reports the unit as being stopped when the new gateway looks.
	r.units[0].Stopping = true
	s = mustOpenJobs(t, r, 3, 5)
	checkJobState(t, s, job.ID, "stopping")
	r.end(job.ID)
	s.Refresh()
	if got := checkJobState(t, s, job.ID, "stopped"); got.ExitCode != nil {
		t.Fatalf("%+v", got)
	}
}

func TestJobsBoundedPendingCleanup(t *testing.T) {
	r := &jobTestRunner{state: "finished", releaseErr: errors.New("cleanup unavailable")}
	s := mustOpenJobs(t, r, 1, 1)
	for range 2 {
		mustStartJob(t, s, "build")
		s.Refresh()
	}
	if _, err := s.Run("alice", "build", &App{}, Invocation{}, RunRequest{}); !errors.Is(err, ErrBusy) {
		t.Fatal("cleanup backlog exceeded limit", err)
	}
	r.releaseErr = nil
	s.Refresh()
	mustStartJob(t, s, "build")
}

func TestStopIsNonBlockingAndRefreshRecordsStopped(t *testing.T) {
	r := &jobTestRunner{state: "running"}
	s := mustOpenJobs(t, r, 2, 5)
	job := mustStartJob(t, s, "build")
	got, err := s.Stop("alice", job.ID)
	if err != nil || got.Status != "stopping" || got.Finished != nil {
		t.Fatalf("stop: %+v, %v", got, err)
	}
	s.Refresh()
	checkJobState(t, s, job.ID, "stopping") // the unit is still shutting down
	// Systemd's kill after TimeoutStopSec is still a stop, never failed or lost.
	r.mu.Lock()
	r.state, r.code = "timed_out", new(137)
	r.mu.Unlock()
	s.Refresh()
	done := checkJobState(t, s, job.ID, "stopped")
	if done.Finished == nil || done.ExitCode != nil || r.releases.Load() != 1 {
		t.Fatalf("%+v releases=%d", done, r.releases.Load())
	}
	// Stopping an already finished job is a no-op that reports the real status.
	again, err := s.Stop("alice", job.ID)
	if err != nil || again.Status != "stopped" || r.stops.Load() != 1 {
		t.Fatalf("%+v %v stops=%d", again, err, r.stops.Load())
	}
}

func TestRestartNeverOverlapsSingleton(t *testing.T) {
	r := &jobTestRunner{state: "running"}
	s := mustOpenJobs(t, r, 3, 5)
	app := &App{Singleton: true}
	inv := Invocation{Argv: []string{"serve"}}
	caller := &Caller{Starter: "tester"}
	first, err := s.Run("alice", "srv", app, inv, RunRequest{Caller: caller})
	if err != nil {
		t.Fatal(err)
	}
	var replacement string
	r.onStart = func(id string) {
		if !r.isEnded(first.ID) {
			t.Error("replacement started while the old unit was alive")
		}
		replacement = id
	}
	got, err := s.Restart("alice", first.ID, app)
	if err != nil || got.Status != "restarting" {
		t.Fatalf("restart: %+v, %v", got, err)
	}
	for range 3 {
		s.Refresh() // old unit still alive
	}
	if _, err := s.Run("alice", "srv", app, inv, RunRequest{}); !errors.Is(err, ErrBusy) || r.starts.Load() != 1 {
		t.Fatalf("second unit of a singleton: %v starts=%d", err, r.starts.Load())
	}
	checkJobState(t, s, first.ID, "restarting")
	r.end(first.ID)
	s.Refresh()
	old := checkJobState(t, s, first.ID, "stopped")
	if r.starts.Load() != 2 || old.ReplacedBy != replacement || old.RestartError != "" {
		t.Fatalf("old=%+v starts=%d", old, r.starts.Load())
	}
	next := checkJobState(t, s, replacement, "running")
	if next.Caller == nil || next.Caller.Starter != "tester" {
		t.Fatalf("caller not carried over: %+v", next.Caller)
	}
	if _, err := s.Run("alice", "srv", app, inv, RunRequest{}); !errors.Is(err, ErrBusy) {
		t.Fatal("singleton must be busy again", err)
	}
}

func TestRestartFailureIsRecorded(t *testing.T) {
	r := &jobTestRunner{state: "running"}
	s := mustOpenJobs(t, r, 2, 5)
	app := &App{}
	first := mustStartJob(t, s, "srv")
	if _, err := s.Restart("alice", first.ID, app); err != nil {
		t.Fatal(err)
	}
	r.end(first.ID)
	r.startErr = errors.New("private detail")
	s.Refresh()
	old := checkJobState(t, s, first.ID, "stopped")
	if old.RestartError == "" || strings.Contains(old.RestartError, "private") {
		t.Fatalf("%+v", old)
	}
}

func TestPlainStopCancelsPendingRestart(t *testing.T) {
	r := &jobTestRunner{state: "running"}
	s := mustOpenJobs(t, r, 2, 5)
	app := &App{}
	job := mustStartJob(t, s, "srv")
	if got, err := s.Restart("alice", job.ID, app); err != nil || got.Status != "restarting" {
		t.Fatal(got, err)
	}
	if got, err := s.Stop("alice", job.ID); err != nil || got.Status != "stopping" {
		t.Fatal(got, err)
	}
	r.end(job.ID)
	s.Refresh()
	if checkJobState(t, s, job.ID, "stopped").ReplacedBy != "" || r.starts.Load() != 1 || r.stops.Load() != 1 {
		t.Fatal("cancelled restart launched or stop repeated")
	}
}

func TestEnvParamsStayOutOfUnitLabel(t *testing.T) {
	r := &jobTestRunner{state: "running"}
	app := &App{Exec: "srv", Params: map[string]Param{
		"n":      {Type: "int", Flag: "-n"},
		"secret": {Type: "string", Env: "SECRET"},
	}}
	s := mustOpenJobs(t, r, 3, 5)
	params := map[string]json.RawMessage{"n": json.RawMessage("3"), "secret": json.RawMessage(`"hunter2"`)}
	first, err := s.Run("alice", "srv", app, Invocation{Argv: []string{"srv", "-n", "3"}, Env: map[string]string{"SECRET": "hunter2"}}, RunRequest{Params: params})
	if err != nil {
		t.Fatal(err)
	}
	label := r.units[0].Label
	b, _ := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(label, labelPrefix))
	if strings.Contains(string(b), "hunter2") || strings.Contains(string(b), `"n"`) {
		t.Fatalf("params in label: %s", b)
	}
	s = mustOpenJobs(t, r, 3, 5)
	if _, err := s.Restart("alice", first.ID, app); !errors.Is(err, ErrNoReplay) {
		t.Fatalf("recovered job restartable without its parameters: %v", err)
	}
}
