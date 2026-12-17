package gw

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

// fake is a Runner whose unit ends after "polls" status calls.
type fake struct {
	Runner
	polls    int32 // status calls that report running; <0 means forever
	state    string
	code     *int
	output   string
	startErr error
	calls    int32
	started  []Invocation
	props    [][]string
	released int
}

func (f *fake) Start(_ context.Context, _ string, props []string, inv Invocation, _ string) error {
	f.started = append(f.started, inv)
	f.props = append(f.props, props)
	return f.startErr
}

func (f *fake) Status(context.Context, string) (string, *int, error) {
	f.calls++
	if n := f.calls; f.polls < 0 || n <= f.polls {
		return "running", nil, nil
	}
	return f.state, f.code, nil
}

func (f *fake) Logs(context.Context, string, int, string) (Output, error) {
	return Output{Text: f.output}, nil
}

func (f *fake) Release(context.Context, string) error { f.released++; return nil }

// loadApps loads apps defined by test blocks in a private installation.
func loadApps(t *testing.T, defs map[string]string) map[string]*App {
	t.Helper()
	base := installation(t)
	for name, body := range defs {
		put(t, base, "apps.d/"+name+".yml", "description: d\nexec: /usr/bin/env\nprofiles: [strict]\n"+body)
	}
	cfg, err := LoadConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	return cfg.Apps
}

func ptr(n int) *int { return &n }

func TestResults(t *testing.T) {
	apps := loadApps(t, map[string]string{
		"plain":   "test: {}\n",
		"match":   "test: {expect_output: 'ok [0-9]+'}\n",
		"seven":   "test: {expect_exit: 7}\n",
		"server":  "test: {running: true, timeout: 1s}\n",
		"notest":  "",
		"withpar": "params: {x: {type: int, flag: -x}}\ntest: {params: {x: 5}}\n",
	})
	for _, tt := range []struct {
		app, status, detail string
		f                   fake
	}{
		{"plain", "PASS", "", fake{state: "finished", code: ptr(0)}},
		{"plain", "FAIL", "exit code 2, want 0", fake{polls: 2, state: "failed", code: ptr(2)}},
		{"plain", "FAIL", "without an exit code", fake{state: "failed"}},
		{"plain", "FAIL", "timed_out", fake{state: "timed_out"}},
		{"plain", "FAIL", "start: boom", fake{startErr: errBoom}},
		{"match", "PASS", "", fake{state: "finished", code: ptr(0), output: "x\nok 42\n"}},
		{"seven", "PASS", "", fake{state: "failed", code: ptr(7)}},
		{"seven", "FAIL", "exit code 0, want 7", fake{state: "finished", code: ptr(0)}},
		{"server", "PASS", "", fake{polls: -1}},
		{"server", "FAIL", "expected a running job", fake{state: "failed", code: ptr(1)}},
		{"plain", "FAIL", "still running", fake{polls: -1}},
		{"notest", "SKIP", "no test block", fake{}},
	} {
		t.Run(tt.app+"/"+tt.status+tt.detail, func(t *testing.T) {
			f := tt.f
			if tt.app == "plain" && f.polls < 0 {
				apps["plain"].Test.Timeout = Duration(10 * time.Millisecond)
			}
			start := time.Now()
			res, err := RunTests(t.Context(), &f, apps, []string{tt.app}, time.Millisecond)
			if err != nil || len(res) != 1 || res[0].Status != tt.status || !strings.Contains(res[0].Detail, tt.detail) {
				t.Fatalf("%+v, %v", res, err)
			}
			if tt.status != "SKIP" && f.released != 1 {
				t.Error("unit not released")
			}
			if tt.status == "SKIP" && len(f.started) != 0 {
				t.Error("skipped app was started")
			}
			if tt.status == "PASS" && tt.app == "server" && time.Since(start) < time.Second {
				t.Error("server check ended before its timeout")
			}
		})
	}
}

var errBoom = &boom{}

type boom struct{}

func (*boom) Error() string { return "boom" }

func TestOutputMismatchAndParams(t *testing.T) {
	defer func(d time.Duration) { outputGrace = d }(outputGrace)
	outputGrace = 50 * time.Millisecond
	apps := loadApps(t, map[string]string{
		"match":   "test: {expect_output: 'ok [0-9]+'}\n",
		"withpar": "params: {x: {type: int, flag: -x}}\ntest: {params: {x: 5}}\n",
	})
	f := &fake{state: "finished", code: ptr(0), output: "nothing here"}
	res, err := RunTests(t.Context(), f, apps, []string{"match"}, 200*time.Millisecond)
	if err != nil || res[0].Status != "FAIL" || !strings.Contains(res[0].Detail, "does not match") {
		t.Fatalf("%+v %v", res, err)
	}
	f = &fake{state: "finished", code: ptr(0)}
	if res, _ = RunTests(t.Context(), f, apps, []string{"withpar"}, time.Millisecond); res[0].Status != "PASS" {
		t.Fatalf("%+v", res)
	}
	if !slices.Equal(f.started[0].Argv, []string{"/usr/bin/env", "-x", "5"}) || !slices.Equal(f.props[0], apps["withpar"].SystemdProperties()) || len(f.props[0]) == 0 {
		t.Fatalf("argv %q props %q", f.started[0].Argv, f.props[0])
	}
}

func TestRunSelectionAndWrite(t *testing.T) {
	apps := loadApps(t, map[string]string{"a": "test: {}\n", "b": ""})
	f := &fake{state: "failed", code: ptr(1)}
	if _, err := RunTests(t.Context(), f, apps, []string{"zzz"}, time.Millisecond); err == nil {
		t.Fatal("unknown app accepted")
	}
	res, err := RunTests(t.Context(), f, apps, []string{"a", "b"}, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if !WriteResults(&out, res) || out.String() != "FAIL  a: exit code 1, want 0\nSKIP  b: no test block\n" {
		t.Fatalf("%q", out.String())
	}
	// Without names every app is checked, system-info (from the starter set) included.
	all, _ := RunTests(t.Context(), &fake{state: "finished", code: ptr(0), output: "Linux"}, apps, nil, time.Millisecond)
	if len(all) != len(apps) {
		t.Fatalf("%d results for %d apps", len(all), len(apps))
	}
}
