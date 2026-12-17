//go:build live

package gw

import (
	"context"
	"crypto/rand"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/KopiasCsaba/ai-command-gateway/examples"
)

// profileProbe reports what a job may do, one "name=ok" or "name=denied" line
// per check, then END. argv[1] is the user's real runtime directory.
const profileProbe = `
import ctypes, errno, mmap, os, shutil, socket, subprocess, sys
run = sys.argv[1]
def check(name, f):
    try:
        f()
        print(name + "=ok")
    except Exception as e:
        print(name + "=denied", type(e).__name__)
def unix_connect(path):
    s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    s.settimeout(2)
    s.connect(path)
def must(cond):
    if not cond:
        raise RuntimeError("visible")
check("unix", lambda: socket.socket(socket.AF_UNIX, socket.SOCK_STREAM).close())
check("inet", lambda: socket.socket(socket.AF_INET, socket.SOCK_STREAM).close())
check("netlink", lambda: socket.socket(socket.AF_NETLINK, socket.SOCK_RAW, 0).close())
check("bus", lambda: unix_connect(run + "/bus"))
check("manager", lambda: unix_connect(run + "/systemd/private"))
check("runtime", lambda: os.listdir(run))
check("home", lambda: must(os.listdir(os.path.expanduser("~")) != []))
check("etc_write", lambda: open("/etc/ai-command-gateway-probe", "w").close())
check("tmp_write", lambda: open("/tmp/probe", "w").close())
check("wx", lambda: mmap.mmap(-1, 4096, prot=mmap.PROT_READ | mmap.PROT_WRITE | mmap.PROT_EXEC).close())
check("dev_mem", lambda: must(os.path.exists("/dev/mem")))
def tmp_exec():
    shutil.copy("/usr/bin/true", "/tmp/t")
    os.chmod("/tmp/t", 0o755)
    subprocess.run(["/tmp/t"], check=True)
def io_uring():
    libc = ctypes.CDLL(None, use_errno=True)
    if libc.syscall(425, 1, 0) < 0 and ctypes.get_errno() == errno.EPERM:
        raise PermissionError("io_uring_setup")
check("etc", lambda: os.listdir("/etc"))
check("tmp_exec", tmp_exec)
check("io_uring", io_uring)
check("parent_environ", lambda: open("/proc/%d/environ" % os.getppid(), "rb").read(1))
print("END")
`

// TestLiveProfiles runs the probe under the shipped profiles and checks that
// strict denies everything but computing and that each allow profile opens
// exactly its one thing, also when several are combined (network also binds
// a few files into /etc for name resolution).
func TestLiveProfiles(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is needed for the probe")
	}
	run := os.Getenv("XDG_RUNTIME_DIR")
	if run == "" {
		t.Fatal("XDG_RUNTIME_DIR is not set")
	}
	s := NewSystemd("127.0.0.1:1")
	if err := s.Manager(); err != nil {
		t.Fatal(err)
	}
	denied := map[string]string{"unix": "denied", "inet": "denied", "netlink": "denied", "bus": "denied", "manager": "denied",
		"runtime": "denied", "home": "denied", "etc_write": "denied", "tmp_write": "ok", "wx": "denied", "dev_mem": "denied", "parent_environ": "denied",
		"etc": "denied", "tmp_exec": "denied", "io_uring": "denied"}
	with := func(open ...string) map[string]string {
		want := map[string]string{}
		for k, v := range denied {
			want[k] = v
		}
		for _, k := range open {
			want[k] = "ok"
		}
		return want
	}
	cases := []struct {
		profiles []string
		want     map[string]string
	}{
		{[]string{"strict"}, with()},
		{[]string{"strict", "network"}, with("inet", "etc")},
		{[]string{"strict", "unix-sockets"}, with("unix")},
		{[]string{"strict", "network", "unix-sockets"}, with("inet", "unix", "etc")},
		{[]string{"strict", "unix-sockets", "network"}, with("inet", "unix", "etc")},
		{[]string{"strict", "jit"}, with("wx")},
	}
	for _, tc := range cases {
		t.Run(strings.Join(tc.profiles, "+"), func(t *testing.T) {
			var props []string
			for _, name := range tc.profiles {
				text, err := examples.Files.ReadFile("profiles.d/" + name + ".conf")
				if err != nil {
					t.Fatal(err)
				}
				lines, err := profileLines(string(text), t.TempDir(), "")
				if err != nil {
					t.Fatal(err)
				}
				props = append(props, lines...)
			}
			got := probe(t, s, props, Invocation{Argv: []string{python, "-I", "-c", profileProbe, run}})
			for check, want := range tc.want {
				if got[check] != want {
					t.Errorf("%s: got %q, want %q", check, got[check], want)
				}
			}
		})
	}
}

// probe runs one job to completion and returns its check results.
func probe(t *testing.T, s Systemd, props []string, inv Invocation) map[string]string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	id := "test-" + rand.Text()
	if err := s.Start(ctx, id, props, inv, labelPrefix); err != nil {
		t.Fatal(err)
	}
	defer s.Release(context.Background(), id)
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for status := "starting"; Active(status); {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-tick.C:
		}
		var err error
		if status, _, err = s.Status(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	text, _, err := waitProbeOutput(ctx, s, id, func(text string) bool { return strings.Contains(text, "END\n") })
	if err != nil {
		t.Fatalf("no probe output (did systemd refuse a profile line? see journalctl --user -u %s): %v\n%s", unit(id), err, text)
	}
	t.Logf("probe output:\n%s", text)
	got := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			got[k], _, _ = strings.Cut(v, " ")
		}
	}
	return got
}
