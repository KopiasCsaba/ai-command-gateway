// Fixtures shared by the tests.
package gw

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/KopiasCsaba/ai-command-gateway/examples"
)

// isolate points HOME and the XDG variables at temporary directories so that
// nothing touches the real user configuration. It returns the default
// configuration directory (not yet created).
func isolate(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(home, "run"))
	t.Setenv("AI_COMMAND_GATEWAY_CONFIG", "")
	return filepath.Join(home, "config", "ai-command-gateway")
}

// installation returns a configuration directory freshly initialized from the
// starter set, with the environment isolated (see isolate).
func installation(t *testing.T) string {
	t.Helper()
	isolate(t)
	base := filepath.Join(t.TempDir(), "cfg")
	if _, err := Init(base); err != nil {
		t.Fatal(err)
	}
	return base
}

// starter returns the embedded starter file name (for example "config.yml").
func starter(t *testing.T, name string) string {
	t.Helper()
	b, err := examples.Files.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// put writes a file below base, creating parent directories.
func put(t *testing.T, base, name, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(base, name)), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, name), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

// readFile returns the content of path.
func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// mustOpenJobs opens a job store or fails the test.
func mustOpenJobs(t *testing.T, r Runner, running, history int) *Jobs {
	t.Helper()
	s, err := Open(r, running, history)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// testRunner is a fake Runner that records calls and can inject failures.
type testRunner struct {
	Runner
	Starts, Stops, Releases, LogCalls        atomic.Int32
	StatusCalls                              atomic.Int32
	OnStart, OnStop, OnRelease               func(string)
	StartErr, StopErr, StatusErr, ReleaseErr error
	Broken                                   atomic.Bool // Logs fail with "private detail".
	mu                                       sync.Mutex
	units                                    []Unit // everything started, as systemd would still list it
	State                                    string
	Code                                     *int
}

func (r *testRunner) Start(ctx context.Context, id string, props []string, inv Invocation, label string) error {
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("unbounded launch")
	}
	r.Starts.Add(1)
	r.mu.Lock()
	r.units = append(r.units, Unit{ID: id, Label: label})
	r.mu.Unlock()
	if r.OnStart != nil {
		r.OnStart(id)
	}
	return r.StartErr
}

func (r *testRunner) Status(context.Context, string) (string, *int, error) {
	r.StatusCalls.Add(1)
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.State, r.Code, r.StatusErr
}

// Set changes the state reported by Status while a test is running.
func (r *testRunner) Set(state string, code *int) {
	r.mu.Lock()
	r.State, r.Code = state, code
	r.mu.Unlock()
}

func (r *testRunner) Stop(ctx context.Context, id string) error {
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("unbounded stop")
	}
	r.Stops.Add(1)
	if r.OnStop != nil {
		r.OnStop(id)
	}
	return r.StopErr
}

func (r *testRunner) Release(_ context.Context, id string) error {
	r.Releases.Add(1)
	if r.OnRelease != nil {
		r.OnRelease(id)
	}
	return r.ReleaseErr
}

func (r *testRunner) Logs(context.Context, string, int, string) (Output, error) {
	r.LogCalls.Add(1)
	if r.Broken.Load() {
		return Output{}, errors.New("private detail")
	}
	return Output{Text: "job output"}, nil
}

// buildJSON builds an invocation from a JSON parameter object.
func buildJSON(a *App, raw []byte) (Invocation, error) {
	params, err := ParseParams(raw)
	if err != nil {
		return Invocation{}, err
	}
	return BuildInvocation(a, params)
}

// Recover lists every unit started so far, like systemd does across a gateway restart.
func (r *testRunner) Recover(context.Context) ([]Unit, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.units), nil
}
