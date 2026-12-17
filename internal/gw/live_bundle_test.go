//go:build live

package gw

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// bundleProbe prints what the job sees of its own bundle.
const bundleProbe = `#!/bin/sh
echo run=ok
if [ -r "$APP_DIR/secret" ]; then echo secret=visible; else echo secret=hidden; fi
if [ -w "$0" ]; then echo script=writable; else echo script=readonly; fi
echo END
`

// TestLiveBundleMount runs a bundle app under strict: it must see and run its
// own exec file read-only, and nothing else of the bundle unless mounted by
// the app's own properties; a writable parent mount must not make the exec
// file writable.
func TestLiveBundleMount(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	s := NewSystemd("127.0.0.1:1")
	if err := s.Manager(); err != nil {
		t.Fatal(err)
	}
	// Outside /tmp and the runtime directory, which strict hides or denies.
	root, err := os.MkdirTemp(home, ".cmdgw-live-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	cases := []struct {
		name, extra string
		secret      string
	}{
		{"exec only", "", "hidden"},
		{"writable parent", "\"BindPaths=${CONFIG_DIR}\"", "visible"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := filepath.Join(root, filepath.Base(t.Name()), "cfg")
			if _, err := Init(base); err != nil {
				t.Fatal(err)
			}
			put(t, base, "apps.d/b/b.yml", "description: b\nexec: ${APP_DIR}/run.sh\nprofiles: [strict]\nproperties: ["+props(tc.extra)+"]\n")
			put(t, base, "apps.d/b/secret", "s")
			put(t, base, "apps.d/b/run.sh", bundleProbe)
			if err := os.Chmod(filepath.Join(base, "apps.d/b/run.sh"), 0700); err != nil {
				t.Fatal(err)
			}
			cfg, err := LoadConfig(base)
			if err != nil {
				t.Fatal(err)
			}
			app := cfg.Apps["b"]
			inv, err := BuildInvocation(app, nil)
			if err != nil {
				t.Fatal(err)
			}
			got := probe(t, s, app.SystemdProperties(), inv)
			want := map[string]string{"run": "ok", "secret": tc.secret, "script": "readonly"}
			for k, v := range want {
				if got[k] != v {
					t.Errorf("%s: got %q, want %q", k, got[k], v)
				}
			}
		})
	}
}

// props joins the case's own property with "-PrivatePIDs=yes" on a host whose
// systemd is older than 257 (README: strict needs it removed there).
func props(extra string) string {
	var p []string
	out, _ := exec.Command("systemctl", "--user", "show", "--property=Version", "--value").Output()
	digits := strings.TrimSpace(string(out))
	if i := strings.IndexFunc(digits, func(r rune) bool { return r < '0' || r > '9' }); i >= 0 {
		digits = digits[:i]
	}
	if v, err := strconv.Atoi(digits); err == nil && v < 257 {
		p = append(p, `"-PrivatePIDs=yes"`)
	}
	if extra != "" {
		p = append(p, extra)
	}
	return strings.Join(p, ", ")
}
