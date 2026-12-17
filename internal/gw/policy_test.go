package gw

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestProfileLines(t *testing.T) {
	isolate(t)
	text := "# comment\n; other comment\n\n[Service]\n  MemoryMax=64M \nWeird Unknown Line\nBindPaths=${HOME}/x:/y\n  [Unit]\nExecStart=/bin/true\n"
	got, err := profileLines(text, "/cfg", "")
	want := []string{"MemoryMax=64M", "Weird Unknown Line", "BindPaths=" + isolatedHome() + "/x:/y", "ExecStart=/bin/true"}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}
	for _, bad := range []string{"MemoryMax=${NOPE}", "Key=a\x00b"} {
		if _, err := profileLines(bad, "/cfg", ""); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestAppProfiles(t *testing.T) {
	base := installation(t)
	put(t, base, "profiles.d/one.conf", "[Service]\nMemoryMax=1G\nPrivateNetwork=yes\n")
	put(t, base, "profiles.d/two.conf", "# net\nPrivateNetwork=no\n")
	put(t, base, "apps.d/multi.yml", "description: x\nexec: /usr/bin/env\nprofiles: [one, two]\nproperties: [\"TasksMax=5\", \"# note\"]\n")
	put(t, base, "apps.d/bare.yml", "description: x\nexec: /usr/bin/env\nprofiles: []\n")
	cfg, err := LoadConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"MemoryMax=1G", "PrivateNetwork=yes", "PrivateNetwork=no", "TasksMax=5"}
	if got := cfg.Apps["multi"].SystemdProperties(); !slices.Equal(got, want) {
		t.Fatalf("got %q; want %q", got, want)
	}
	if got := cfg.Apps["bare"].SystemdProperties(); len(got) != 0 {
		t.Fatalf("empty profile list gave %q", got)
	}
	public, err := json.Marshal(cfg.Apps["multi"])
	if err != nil || strings.Contains(string(public), "MemoryMax") || strings.Contains(string(public), "profile") {
		t.Fatalf("profile settings in public schema: %s %v", public, err)
	}
	for _, override := range []string{`{"profiles":["one"]}`, `{"properties":["MemoryMax=infinity"]}`} {
		if _, err := buildJSON(cfg.Apps["multi"], []byte(override)); err == nil {
			t.Errorf("client set %s", override)
		}
	}
	// Omitting profiles means none, even when a "default" profile exists.
	put(t, base, "profiles.d/default.conf", "TasksMax=7\n")
	put(t, base, "apps.d/implicit.yml", "description: x\nexec: /usr/bin/env\n")
	cfg, err = LoadConfig(base)
	if err != nil || len(cfg.Apps["implicit"].SystemdProperties()) != 0 {
		t.Fatalf("implicit profiles: %v %q", err, cfg.Apps["implicit"].SystemdProperties())
	}
}

func isolatedHome() string { return os.Getenv("HOME") }

func TestTestBlock(t *testing.T) {
	base := installation(t)
	app := "description: x\nexec: /usr/bin/env\nprofiles: [strict]\nparams: {n: {type: int, flag: -n, max: 5}}\n"
	put(t, base, "apps.d/t.yml", app+"test: {params: {n: 3}, expect_exit: 2, expect_output: 'a+b', timeout: 5s}\n")
	cfg, err := LoadConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	tst := cfg.Apps["t"].Test
	inv, err := tst.Invocation(cfg.Apps["t"])
	if err != nil || !slices.Equal(inv.Argv, []string{"/usr/bin/env", "-n", "3"}) || tst.expectedExit() != 2 || !tst.outputMatches("xaab") || tst.outputMatches("b") {
		t.Fatalf("%+v %v", inv, err)
	}
	if public, _ := json.Marshal(cfg.Apps["t"]); strings.Contains(string(public), "expect") {
		t.Fatalf("test block in public schema: %s", public)
	}
	put(t, base, "apps.d/t.yml", app+"test: {}\n")
	if cfg, err = LoadConfig(base); err != nil || cfg.Apps["t"].Test.Timeout != defaultTestTimeout || cfg.Apps["t"].Test.expectedExit() != 0 {
		t.Fatalf("defaults: %v", err)
	}
	for name, body := range map[string]string{
		"invalid param":     "test: {params: {n: 9}}",
		"unknown param":     "test: {params: {zz: 1}}",
		"bad regexp":        "test: {expect_output: '('}",
		"short timeout":     "test: {timeout: 100ms}",
		"long timeout":      "test: {timeout: 1h}",
		"numeric timeout":   "test: {timeout: 5}",
		"running and exit":  "test: {running: true, expect_exit: 0}",
		"unknown key":       "test: {expect: 1}",
		"exit not a number": "test: {expect_exit: zero}",
	} {
		put(t, base, "apps.d/t.yml", app+body+"\n")
		if _, err := LoadConfig(base); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// An app that does not list strict first runs with less than the baseline;
// check reports it as a warning, without refusing the configuration.
func TestProblemsUnconfined(t *testing.T) {
	base := installation(t)
	put(t, base, "apps.d/bare.yml", "description: x\nexec: /usr/bin/env\n")
	put(t, base, "apps.d/late.yml", "description: x\nexec: /usr/bin/env\nprofiles: [network, strict]\n")
	cfg, err := LoadConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(cfg.Problems(), "\n")
	for _, want := range []string{"app bare: does not list strict first", "app late: does not list strict first"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "system-info") {
		t.Errorf("starter app reported:\n%s", got)
	}
}

// An executable that others could replace (the file or a directory above
// it is group/other-writable) is reported as a warning, not refused.
func TestProblemsUntrustedExec(t *testing.T) {
	base := installation(t)
	dir := filepath.Join(t.TempDir(), "bin")
	// The temporary directories follow the umask; a group-writable one would
	// make even the trusted case untrusted.
	for _, p := range []string{filepath.Dir(filepath.Dir(dir)), filepath.Dir(dir)} {
		if err := os.Chmod(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	prog := filepath.Join(dir, "prog")
	if err := os.WriteFile(prog, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	put(t, base, "apps.d/w.yml", "description: x\nexec: "+prog+"\nprofiles: [strict]\n")
	load := func() string {
		cfg, err := LoadConfig(base)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(cfg.Problems(), "\n")
	}
	if got := load(); strings.Contains(got, "app w:") {
		t.Fatalf("trusted exec reported:\n%s", got)
	}
	for _, p := range []string{prog, dir} {
		mode := os.FileMode(0o755)
		if err := os.Chmod(p, mode|0o022); err != nil {
			t.Fatal(err)
		}
		want := "app w: executable " + prog + ": " + p + " is writable by group or others"
		if got := load(); !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
		os.Chmod(p, mode)
	}
}

// A parameter routed to a loader/shell/interpreter variable is a warning;
// an ordinary name and the fixed env map are not.
func TestProblemsRiskyEnv(t *testing.T) {
	base := installation(t)
	put(t, base, "apps.d/e.yml", "description: x\nexec: /usr/bin/env\nprofiles: [strict]\nenv: {PATH: /usr/bin}\nparams:\n"+
		"  a: {type: string, env: LD_PRELOAD}\n  b: {type: string, env: PATH}\n  c: {type: string, env: MY_TOKEN}\n")
	cfg, err := LoadConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(cfg.Problems(), "\n")
	for _, want := range []string{"app e: parameter a sets LD_PRELOAD", "app e: parameter b sets PATH"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "MY_TOKEN") || strings.Count(got, "app e:") != 2 {
		t.Errorf("unexpected warnings:\n%s", got)
	}
}

// A line starting with "-" removes every identical earlier line, from a
// profile or from properties; it must match one, and check reports it.
func TestRemoveLines(t *testing.T) {
	base := installation(t)
	put(t, base, "profiles.d/one.conf", "PrivatePIDs=yes\nInaccessiblePaths=-/a\nInaccessiblePaths=-/b\n")
	put(t, base, "profiles.d/loose.conf", "-InaccessiblePaths=-/a\n")
	put(t, base, "apps.d/r.yml", "description: x\nexec: /usr/bin/env\nprofiles: [one, loose]\nproperties: [\"-PrivatePIDs=yes\", \"PrivatePIDs=yes\"]\n")
	cfg, err := LoadConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"InaccessiblePaths=-/b", "PrivatePIDs=yes"}
	if got := cfg.Apps["r"].SystemdProperties(); !slices.Equal(got, want) {
		t.Fatalf("got %q; want %q", got, want)
	}
	got := strings.Join(cfg.Problems(), "\n")
	for _, w := range []string{`app r: removes "InaccessiblePaths=-/a" (profile one)`, `app r: removes "PrivatePIDs=yes" (profile one)`} {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q in:\n%s", w, got)
		}
	}
	// Nothing earlier to remove (a typo, or the wrong order) is an error.
	for _, props := range []string{`["-PrivatePID=yes"]`, `["-TasksMax=5", "TasksMax=5"]`, `["-"]`} {
		put(t, base, "apps.d/r.yml", "description: x\nexec: /usr/bin/env\nprofiles: [one]\nproperties: "+props+"\n")
		if _, err := LoadConfig(base); err == nil {
			t.Errorf("accepted properties %s", props)
		}
	}
}
