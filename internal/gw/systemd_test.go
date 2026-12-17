package gw

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// unit names a job unit as the test runners (port 1) do.
func unit(id string) string { return NewSystemd("127.0.0.1:1").unit(id) }

func systemFixture(t *testing.T) Systemd {
	t.Helper()
	return NewSystemd("127.0.0.1:1")
}

func TestLaunchArguments(t *testing.T) {
	s := systemFixture(t)
	ctx := t.Context()
	var args []string
	inv := Invocation{Argv: []string{"/usr/bin/printf", "%s", `$HOME --property=PrivateNetwork=no; data`}, Env: map[string]string{"ZED": "$HOME blue", "ALPHA": "a"}}
	s.command = func(_ context.Context, tool string, a ...string) (Output, error) {
		if tool != "systemd-run" {
			t.Fatal(tool)
		}
		args = a
		return Output{}, nil
	}
	props := []string{"PrivateNetwork=yes", "MemoryMax=256M", "BindPaths=/srv/a", "BindPaths=/srv/b", "Weird Line"}
	if err := s.Start(ctx, "abc", props, inv, "aicmdgateway job LABEL"); err != nil {
		t.Fatal(err)
	}
	sep := slices.Index(args, "--")
	if sep < 0 || !slices.Equal(args[sep+1:], inv.Argv) {
		t.Fatalf("argument boundaries changed: %q", args)
	}
	opts := args[:sep]
	for _, arg := range []string{"--user", "--unit=aicmdgateway-1-abc.service", "--expand-environment=no", "--remain-after-exit",
		"--property=SyslogIdentifier=aicmdgateway-1-abc.service", "--property=KillMode=control-group", "--property=StandardOutput=journal",
		"--setenv=ALPHA=a", "--setenv=ZED=$HOME blue", "--description=aicmdgateway job LABEL"} {
		if !slices.Contains(opts, arg) {
			t.Errorf("missing %s", arg)
		}
	}
	// Profile lines are passed through verbatim and in order, before the
	// gateway's own properties.
	first := slices.Index(opts, "--property=PrivateNetwork=yes")
	for i, p := range props {
		if opts[first+i] != "--property="+p {
			t.Fatalf("property %d: got %q", i, opts[first+i])
		}
	}
	if slices.Index(opts, "--property=KillMode=control-group") < first+len(props) {
		t.Error("gateway properties must come after the profile")
	}
	if strings.Contains(strings.Join(args[sep:], " "), "LABEL") || strings.Contains(strings.Join(args, " "), "--setenv=AI_COMMAND_GATEWAY") {
		t.Fatal("the label must stay out of the job's command line and environment")
	}
	if slices.Contains(opts, "--collect") || strings.Contains(strings.Join(opts, " "), "$HOME --property") {
		t.Fatal("early collection or raw parameter among options")
	}
	if err := s.Start(ctx, "abc", nil, Invocation{}, ""); err == nil {
		t.Error("empty command accepted")
	}
}

func TestSystemdState(t *testing.T) {
	const success = "ActiveState=active\nSubState=exited\nResult=success\nExecMainCode=1\nExecMainStatus=0"
	for _, tt := range []struct {
		show, state string
		code        *int
		release     string
	}{
		{"LoadState=not-found", "lost", nil, ""}, {"ActiveState=activating", "starting", nil, ""}, {"ActiveState=active\nSubState=running", "running", nil, ""}, {"ActiveState=deactivating", "running", nil, ""},
		{success, "finished", new(0), "stop"}, {"ActiveState=failed\nResult=timeout\nExecMainCode=2\nExecMainStatus=15", "timed_out", nil, "reset-failed"}, {"ActiveState=failed\nExecMainCode=1\nExecMainStatus=3", "failed", new(3), "reset-failed"},
		{"ActiveState=inactive\nResult=success", "failed", nil, "reset-failed"}, {"ExecMainCode=1\nExecMainStatus=bad", "", nil, ""}, {"unknown", "", nil, ""},
	} {
		t.Run(tt.state, func(t *testing.T) {
			s := systemFixture(t)
			var release string
			s.command = func(_ context.Context, name string, a ...string) (Output, error) {
				if name != "systemctl" || a[0] != "--user" || a[len(a)-1] != unit("abc") {
					t.Fatalf("unexpected %v", a)
				}
				if a[1] != "show" {
					release = a[1]
				}
				return Output{Text: tt.show}, nil
			}
			state, code, err := s.Status(t.Context(), "abc")
			if state != tt.state || !reflect.DeepEqual(code, tt.code) || (err != nil) != (tt.state == "") {
				t.Fatalf("%s %v %v", state, code, err)
			}
			if !Active(state) && state != "" {
				if err := s.Release(t.Context(), "abc"); err != nil || release != tt.release {
					t.Fatalf("release: %v %q", err, release)
				}
			}
		})
	}
}

func TestManagerAndTools(t *testing.T) {
	s := systemFixture(t)
	failure := errors.New("no manager")
	s.command = func(context.Context, string, ...string) (Output, error) { return Output{}, failure }
	if !errors.Is(s.Manager(), failure) {
		t.Fatal("missed failed manager")
	}
	if _, _, err := s.Status(t.Context(), "abc"); err == nil {
		t.Fatal("temporary error treated as terminal")
	}
	s.command = func(_ context.Context, tool string, args ...string) (Output, error) {
		if tool == "journalctl" && (!slices.Contains(args, "_SYSTEMD_USER_UNIT="+unit("abc")) || !slices.Contains(args, "--lines=4")) {
			t.Fatal(args)
		}
		return Output{}, nil
	}
	if err := s.Manager(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Logs(t.Context(), "abc", 4, ""); err != nil {
		t.Fatal(err)
	}
	out, err := runTool(t.Context(), "head", "-c", "70000", "/dev/zero")
	if err != nil || !out.Truncated || len(out.Text) != outputLimit {
		t.Fatalf("output not bounded: %v %v %d", err, out.Truncated, len(out.Text))
	}
	if _, err := runTool(t.Context(), "false"); err == nil {
		t.Error("lost tool failure")
	}
}

func TestToolResolution(t *testing.T) {
	dir := t.TempDir()
	tool := filepath.Join(dir, "cgw-fake-tool")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	got, err := lookTool("cgw-fake-tool")
	if err != nil || got != tool {
		t.Fatalf("lookTool = %q, %v", got, err)
	}
	t.Cleanup(func() { toolPaths.Delete("cgw-fake-tool") })
	t.Setenv("PATH", "")
	if again, _ := lookTool("cgw-fake-tool"); again != tool {
		t.Fatal("resolution not remembered")
	}
	if _, err := runTool(t.Context(), "cgw-missing-tool"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing tool: %v", err)
	}
}

func TestMemory(t *testing.T) {
	s := systemFixture(t)
	var args []string
	s.command = func(_ context.Context, tool string, a ...string) (Output, error) {
		args = append([]string{tool}, a...)
		return Output{Text: "Id=aicmdgateway-1-aaa.service\nMemoryCurrent=1048576\n\nId=aicmdgateway-1-bbb.service\nMemoryCurrent=[not set]\n\nId=aicmdgateway-1-ccc.service\nMemoryCurrent=18446744073709551615\n\nId=aicmdgateway-1-ddd.service\nMemoryCurrent=7\n"}, nil
	}
	got, err := s.Memory(t.Context(), []string{"aaa", "bbb", "ccc", "ddd"})
	if err != nil || !reflect.DeepEqual(got, map[string]uint64{"aaa": 1 << 20, "ddd": 7}) {
		t.Fatalf("%v, %v", got, err)
	}
	want := []string{"systemctl", "--user", "show", "--no-pager", "--property=Id,MemoryCurrent", "aicmdgateway-1-aaa.service", "aicmdgateway-1-bbb.service", "aicmdgateway-1-ccc.service", "aicmdgateway-1-ddd.service"}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("argv %q", args)
	}
	args = nil
	if got, err := s.Memory(t.Context(), nil); err != nil || got != nil || args != nil {
		t.Fatal("empty request must not call the manager")
	}
}

func TestRecover(t *testing.T) {
	s := systemFixture(t)
	var calls [][]string
	s.command = func(_ context.Context, tool string, a ...string) (Output, error) {
		calls = append(calls, append([]string{tool}, a...))
		if a[1] == "list-units" {
			return Output{Text: "aicmdgateway-1-aaa.service loaded active exited Description one\n● aicmdgateway-1-bbb.service loaded failed failed Description two\naicmdgateway-1-ccc.service loaded active running Description three\naicmdgateway-8765-zzz.service loaded active running Description foreign\n"}, nil
		}
		return Output{Text: "Id=aicmdgateway-1-aaa.service\nDescription=aicmdgateway job AAA\nActiveState=active\nResult=success\n\nId=aicmdgateway-1-bbb.service\nDescription=aicmdgateway job BBB\nActiveState=deactivating\nResult=success\n\nId=aicmdgateway-1-ccc.service\nDescription=aicmdgateway job CCC\nActiveState=deactivating\nResult=timeout\n"}, nil
	}
	got, err := s.Recover(t.Context())
	want := []Unit{{ID: "aaa", Label: "aicmdgateway job AAA"}, {ID: "bbb", Label: "aicmdgateway job BBB", Stopping: true}, {ID: "ccc", Label: "aicmdgateway job CCC"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%v, %v", got, err)
	}
	if len(calls) != 2 || calls[1][len(calls[1])-3] != "aicmdgateway-1-aaa.service" || calls[1][len(calls[1])-1] != "aicmdgateway-1-ccc.service" {
		t.Fatalf("show must name the listed units: %q", calls)
	}
	// Nothing listed: no second call.
	calls = nil
	s.command = func(_ context.Context, tool string, a ...string) (Output, error) {
		calls = append(calls, a)
		return Output{}, nil
	}
	if got, err := s.Recover(t.Context()); err != nil || got != nil || len(calls) != 1 {
		t.Fatalf("%v %v %q", got, err, calls)
	}
}
