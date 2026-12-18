package main

import (
	"bytes"
	"context"
	"debug/elf"
	"encoding/json"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/KopiasCsaba/ai-command-gateway/examples"
	"github.com/KopiasCsaba/ai-command-gateway/internal/gw"
)

func TestCLI(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires regular user")
	}
	// First run initializes the XDG default location (here a temporary one).
	isolate(t)
	var out bytes.Buffer
	for _, args := range [][]string{{"version"}, {"help"}, {"init"}, {"init", filepath.Join(t.TempDir(), "elsewhere")}, {"check"}, {"curl"}, {"curl", "system-info"}, {"skill"}, {"skill", "local"}, {"explain", "system-info", "{}"}} {
		out.Reset()
		if err := run(args, &out); err != nil || out.Len() == 0 {
			t.Fatalf("%v: %v", args, err)
		}
	}
	var explained struct {
		Argv []string `json:"argv"`
	}
	if err := json.Unmarshal(out.Bytes(), &explained); err != nil || !reflect.DeepEqual(explained.Argv, []string{"/usr/bin/uname", "-sr"}) {
		t.Fatal(err, out.String())
	}
	for _, args := range [][]string{{"unknown"}, {"version", "junk"}, {"explain"}, {"explain", "x", "{}"}, {"explain", "system-info", "[]"}, {"curl", "nope"}, {"curl", "a", "b"}, {"skill", "nobody"}, {"skill", "a", "b"}, {"apps"}, {"run", "system-info"}} {
		if run(args, io.Discard) == nil {
			t.Errorf("accepted %v", args)
		}
	}
}

func TestCurlLines(t *testing.T) {
	base := installation(t)
	put(t, base, "apps.d/tested.yml", "description: d\nexec: /usr/bin/true\nparams:\n  n: {type: int, flag: -n, required: true}\ntest:\n  params: {n: 7}\n")
	put(t, base, "apps.d/defaulted.yml", "description: d\nexec: /usr/bin/true\nparams:\n  m: {type: int, flag: -m, required: true, default: 3}\n  o: {type: int, flag: -o}\n")
	put(t, base, "apps.d/bare.yml", "description: d\nexec: /usr/bin/true\nparams:\n  who: {type: string, flag: -w, required: true}\n")
	put(t, base, "config.yml", strings.Replace(readFile(t, filepath.Join(base, "config.yml")), "apps: [system-info]", "apps: [system-info, tested, defaulted, bare]", 1))
	t.Chdir(filepath.Dir(base)) // a relative --config must still give an absolute token path
	curl := func(args ...string) string {
		var out bytes.Buffer
		if err := run(append([]string{"--config", "cfg", "curl"}, args...), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	all := curl()
	for _, heading := range []string{
		"List available apps", "Run system-info", "Run tested", "Run defaulted", "Run bare",
		"List your jobs", "Check job status", "Show the last 20 log entries",
		"Stop a job", "Restart a job with the same parameters",
	} {
		if !regexp.MustCompile(`# ` + regexp.QuoteMeta(heading) + `\n\n\s*curl -sS `).MatchString(all) {
			t.Errorf("missing curl command under %q", heading)
		}
	}
	for _, want := range []string{
		`-d '{"params":{"n":7}}' 'http://127.0.0.1:8765/apps/tested/run`,
		`-d '{"params":{"m":3}}' 'http://127.0.0.1:8765/apps/defaulted/run`,
		`-d '{"params":{"who":"<who>"}}' 'http://127.0.0.1:8765/apps/bare/run`,
		`-d '{"params":{}}' 'http://127.0.0.1:8765/apps/system-info/run`,
		"/jobs\n", "/jobs/JOB_ID/restart\n", "$(cat " + filepath.Join(base, "tokens", "local") + ")",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %q in\n%s", want, all)
		}
	}
	if one := curl("bare"); strings.Count(one, "/run?") != 1 || !strings.Contains(one, "apps/bare/run") {
		t.Errorf("one app expected:\n%s", one)
	}
}

func TestBinary(t *testing.T) {
	exe := copyBinary(t)
	def := isolate(t) // the default location under the isolated XDG_CONFIG_HOME
	cwd := t.TempDir()
	f, err := elf.Open(exe)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, p := range f.Progs {
		if p.Type == elf.PT_INTERP {
			t.Fatal("dynamic linker required")
		}
	}
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(exe, args...)
		cmd.Dir = cwd
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s %v", args, out, err)
		}
		return string(out)
	}
	// A fresh init initializes the installation and prints the first-run help.
	if out := run("init"); !strings.Contains(out, "curl -sS") {
		t.Fatalf("expected first-run help, got %s", out)
	}
	run("check")
	original := readFile(t, filepath.Join(def, "tokens/local"))
	run("init")
	if readFile(t, filepath.Join(def, "tokens/local")) != original {
		t.Fatal("overwrote token")
	}
	run("check")
	put(t, def, "apps.d/example.yml", "description: label\nexec: /usr/bin/printf\nargs: ['%s\\n']\nparams:\n  label: {positional: true, type: regexp, pattern: '[a-z]+', required: true}\n")
	if !strings.Contains(run("explain", "example", `{"label":"test"}`), `"test"`) {
		t.Fatal("wrong invocation")
	}
	if out := run("--config", def, "check"); !strings.Contains(out, "Configuration valid") {
		t.Fatal(out)
	}
	if files, err := os.ReadDir(cwd); err != nil || len(files) != 0 {
		t.Fatal("wrote into cwd")
	}
}

func TestConfigLocation(t *testing.T) {
	def := isolate(t)
	custom := filepath.Join(t.TempDir(), "custom")
	if _, err := gw.Init(custom); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		env  string
		want string
		rest int // arguments left after the location
		expl bool
	}{
		{nil, "", def, 0, false},
		{[]string{"check"}, custom, custom, 1, true},
		{[]string{"--config", "/x", "check"}, custom, "/x", 1, true},
		{[]string{"--config=/y", "check"}, "", "/y", 1, true},
	} {
		t.Setenv("AI_COMMAND_GATEWAY_CONFIG", tc.env)
		path, explicit, rest, err := configPath(tc.args)
		if err != nil || path != tc.want || explicit != tc.expl || len(rest) != tc.rest {
			t.Errorf("%v env=%q: %q %v %v %v", tc.args, tc.env, path, explicit, rest, err)
		}
	}
	if _, _, _, err := configPath([]string{"--config"}); err == nil {
		t.Error("accepted --config without a path")
	}
	// An explicit but missing location is an error, never a new installation.
	t.Setenv("AI_COMMAND_GATEWAY_CONFIG", filepath.Join(t.TempDir(), "absent"))
	if err := run([]string{"check"}, io.Discard); err == nil {
		t.Fatal("missing explicit config accepted")
	}
	if _, err := os.Stat(def); err == nil {
		t.Fatal("touched the default location")
	}
}

// fakeHost is a host without systemd; only what serve touches is implemented.
type fakeHost struct{ gw.Runner }

func (*fakeHost) Manager() error { return nil }

func (*fakeHost) Recover(context.Context) ([]gw.Unit, error) { return nil, nil }

func TestServeBindFailure(t *testing.T) {
	base := installation(t)
	cfg, err := gw.LoadConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Listen = gw.ListenAddrs{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("192.0.2.1")}
	var output strings.Builder
	if err := serve(context.Background(), cfg, &fakeHost{}, &output); err == nil {
		t.Fatal("missing bind failure")
	}
	if output.Len() != 0 {
		t.Fatalf("announced readiness before binding: %s", output.String())
	}
}

func TestGracefulShutdown(t *testing.T) {
	base := installation(t)
	cfg, err := gw.LoadConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Port = l.Addr().(*net.TCPAddr).Port
	l.Close()
	// Two listen addresses: both must answer and both must shut down.
	cfg.Listen = gw.ListenAddrs{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("127.0.0.2")}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, cfg, &fakeHost{}, io.Discard) }()
	for _, addr := range cfg.Addrs() {
		for i := 0; ; i++ {
			res, err := http.Get("http://" + addr + "/apps")
			if err == nil {
				res.Body.Close()
				if res.StatusCode != http.StatusUnauthorized {
					t.Fatalf("%s: status %d, want 401", addr, res.StatusCode)
				}
				break
			}
			if i > 100 {
				t.Fatal("server did not start on", addr, err)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("shutdown returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not return after cancellation")
	}
}

// serve writes every skill file before it accepts requests and logs each one
// with ~ for the home directory; a failed write is a warning, not an error.
// The skill command prints the same text.
func TestServeWritesSkills(t *testing.T) {
	base := installation(t)
	home := os.Getenv("HOME")
	put(t, home, "blocked", "a file, not a folder")
	put(t, base, "config.yml", strings.Replace(readFile(t, filepath.Join(base, "config.yml")), "apps: [system-info]",
		"apps: [system-info]\n    skill_files: [~/.claude/skills/ai-command-gateway/SKILL.md, ~/blocked/SKILL.md]", 1))
	cfg, err := gw.LoadConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Port = l.Addr().(*net.TCPAddr).Port
	l.Close()
	var log bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, cfg, &fakeHost{}, &log) }()
	for i := 0; ; i++ {
		res, err := http.Get(cfg.URL() + "/apps")
		if err == nil {
			res.Body.Close()
			break
		}
		if i > 100 {
			t.Fatal("server did not start", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	out := log.String()
	for _, want := range []string{
		"updated ~/.claude/skills/ai-command-gateway/SKILL.md: client \"local\", 1 app with its parameters\n",
		"warning: skill file ~/blocked/SKILL.md for client local not written: mkdir ~/blocked: not a directory\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, home) || strings.Index(out, "updated ") > strings.Index(out, "serving on") {
		t.Errorf("home not shortened or skill written after serving:\n%s", out)
	}
	written := readFile(t, filepath.Join(home, ".claude/skills/ai-command-gateway/SKILL.md"))
	var printed bytes.Buffer
	if err := run([]string{"--config", base, "skill"}, &printed); err != nil {
		t.Fatal(err)
	}
	// Same folder name as the fallback, so the text must be identical apart
	// from the listen address this test changed.
	if strings.ReplaceAll(written, cfg.Addrs()[0], "127.0.0.1:8765") != printed.String() {
		t.Errorf("skill command differs from the written file:\n%s\n---\n%s", printed.String(), written)
	}
}

// Every shipped example, with the .disabled ones switched on, must load and
// pass "check"; missing executables are reported as warnings, not failures.
func TestExamplesCheck(t *testing.T) {
	isolate(t)
	dir := filepath.Join(t.TempDir(), "cfg")
	if _, err := gw.Init(dir); err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{gw.AppsDir, gw.ProfilesDir} {
		files, err := os.ReadDir(filepath.Join(dir, sub))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			name, ok := strings.CutSuffix(f.Name(), ".disabled.yml")
			if ok {
				name += ".yml"
			} else if f.IsDir() {
				name, ok = strings.CutSuffix(f.Name(), ".disabled")
			}
			if ok {
				if err := os.Rename(filepath.Join(dir, sub, f.Name()), filepath.Join(dir, sub, name)); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	var out bytes.Buffer
	if err := run([]string{"--config", dir, "check"}, &out); err != nil {
		t.Fatal(err, out.String())
	}
	cfg, err := gw.LoadConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	for name, app := range cfg.Apps {
		_, err := os.Stat(app.Exec)
		if warned := strings.Contains(out.String(), "app "+name+": executable "); (err != nil) != warned {
			t.Errorf("%s: exec stat error %v but warned=%v\n%s", name, err, warned, out.String())
		}
	}
	for name, app := range cfg.Apps {
		if app.Test == nil {
			t.Errorf("example %s has no test: block", name)
		}
	}
}

// Every setting the loader understands must appear (in code or in a comment)
// in the shipped examples, so the starter files document the whole format.
func TestExamplesMentionEveryField(t *testing.T) {
	var all strings.Builder
	err := fs.WalkDir(examples.Files, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := examples.Files.ReadFile(name)
		all.Write(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	text := all.String()
	for _, typ := range []reflect.Type{reflect.TypeFor[gw.Config](), reflect.TypeFor[gw.Client](), reflect.TypeFor[gw.App](), reflect.TypeFor[gw.Param](), reflect.TypeFor[gw.Test]()} {
		for f := range typ.Fields() {
			key := f.Tag.Get("yaml")
			if key == "" || key == "-" {
				continue
			}
			if !regexp.MustCompile(`(^|[\s{,#])` + regexp.QuoteMeta(key) + `:`).MatchString(text) {
				t.Errorf("%s key %q is not shown in examples/", typ.Name(), key)
			}
		}
	}
	for _, key := range []string{"starter", "description", "pid"} { // the caller object of run requests
		if !strings.Contains(text, key) {
			t.Errorf("caller field %q is not documented", key)
		}
	}
}

func isolate(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	t.Setenv("AI_COMMAND_GATEWAY_CONFIG", "")
	return filepath.Join(home, "config", "ai-command-gateway")
}

func installation(t *testing.T) string {
	t.Helper()
	isolate(t)
	base := filepath.Join(t.TempDir(), "cfg")
	if _, err := gw.Init(base); err != nil {
		t.Fatal(err)
	}
	return base
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func put(t *testing.T, base, name, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(base, name)), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, name), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

// copyBinary returns a private copy of the gateway binary named by
// GATEWAY_BINARY, or skips the test when it is not set (see make test-live).
func copyBinary(t *testing.T) string {
	t.Helper()
	source := os.Getenv("GATEWAY_BINARY")
	if source == "" {
		t.Skip("run make test-live")
	}
	path := filepath.Join(t.TempDir(), "ai-command-gateway")
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCount(t *testing.T) {
	for n, want := range map[int]string{0: "0 apps", 1: "1 app", 2: "2 apps"} {
		if got := count(n, "app"); got != want {
			t.Errorf("count(%d) = %q, want %q", n, got, want)
		}
	}
}
