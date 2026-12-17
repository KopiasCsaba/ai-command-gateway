package gw

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"
)

// Result is the outcome of one app's check.
type Result struct {
	App    string
	Status string // PASS, FAIL or SKIP
	Detail string
}

// outputGrace is how long the journal may lag behind a finished job.
var outputGrace = 3 * time.Second

// RunTests checks the named apps (all if names is empty), one after the other, and
// returns their results in name order. An unknown name is an error.
func RunTests(ctx context.Context, r Runner, apps map[string]*App, names []string, poll time.Duration) ([]Result, error) {
	if len(names) == 0 {
		names = slices.Sorted(maps.Keys(apps))
	}
	for _, name := range names {
		if apps[name] == nil {
			return nil, fmt.Errorf("unknown app %q", name)
		}
	}
	var results []Result
	for _, name := range names {
		app := apps[name]
		if app.Test == nil {
			results = append(results, Result{name, "SKIP", "no test block"})
			continue
		}
		detail := check(ctx, r, app, poll)
		if detail == "" {
			results = append(results, Result{name, "PASS", ""})
		} else {
			results = append(results, Result{name, "FAIL", detail})
		}
	}
	return results, nil
}

// WriteResults prints one line per result and reports whether any check failed.
func WriteResults(w io.Writer, results []Result) (failed bool) {
	for _, res := range results {
		line := fmt.Sprintf("%-5s %s", res.Status, res.App)
		if res.Detail != "" {
			line += ": " + res.Detail
		}
		fmt.Fprintln(w, line)
		failed = failed || res.Status == "FAIL"
	}
	return failed
}

// check returns "" when the app passes, otherwise the reason it failed.
func check(ctx context.Context, r Runner, app *App, poll time.Duration) string {
	t := app.Test
	inv, err := t.Invocation(app)
	if err != nil {
		return err.Error()
	}
	id := "test-" + strings.ToLower(rand.Text())
	defer func() {
		// Release also stops a unit that is still active. Use a fresh context:
		// the caller's may be the reason we are here.
		cleanup, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		r.Release(cleanup, id)
	}()

	startCtx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	if err := r.Start(startCtx, id, app.SystemdProperties(), inv, "ai-command-gateway test"); err != nil {
		return "start: " + err.Error()
	}
	deadline := time.Now().Add(time.Duration(t.Timeout))
	var state string
	var code *int
	for {
		state, code, err = r.Status(ctx, id)
		if err != nil {
			return "status: " + err.Error()
		}
		if !Active(state) || !time.Now().Before(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err().Error()
		case <-time.After(poll):
		}
	}
	switch {
	case t.Running && Active(state):
	case t.Running:
		return fmt.Sprintf("expected a running job, but it ended (%s%s)", state, exitText(code))
	case Active(state):
		return fmt.Sprintf("still running after %s", time.Duration(t.Timeout))
	case state != "finished" && state != "failed":
		return fmt.Sprintf("job ended as %s%s", state, exitText(code))
	case code == nil:
		return "job ended without an exit code (killed by a signal?)"
	case *code != t.expectedExit():
		return fmt.Sprintf("exit code %d, want %d", *code, t.expectedExit())
	}
	return matchOutput(ctx, r, id, t, poll)
}

func exitText(code *int) string {
	if code == nil {
		return ""
	}
	return fmt.Sprintf(", exit code %d", *code)
}

// matchOutput waits briefly for the journal to show output matching
// expect_output.
func matchOutput(ctx context.Context, r Runner, id string, t *Test, poll time.Duration) string {
	if t.ExpectOutput == "" {
		return ""
	}
	end := time.Now().Add(outputGrace)
	last := ""
	for {
		out, err := r.Logs(ctx, id, 500, "")
		if err == nil {
			if t.outputMatches(out.Text) {
				return ""
			}
			last = out.Text
		} else {
			last = "logs: " + err.Error()
		}
		if !time.Now().Before(end) {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err().Error()
		case <-time.After(poll):
		}
	}
	last = strings.TrimSpace(last)
	if len(last) > 200 {
		last = "..." + last[len(last)-200:]
	}
	return fmt.Sprintf("output does not match %q (last output: %q)", t.ExpectOutput, last)
}
