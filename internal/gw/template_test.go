package gw

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestExpand(t *testing.T) {
	isolate(t)
	home := os.Getenv("HOME")
	uid := os.Getuid()
	t.Setenv("XDG_RUNTIME_DIR", "/run/test")
	for in, want := range map[string]string{
		"~":                          home,
		"~/x":                        home + "/x",
		"${HOME}/a/${UID}":           home + "/a/" + strconv.Itoa(uid),
		"${XDG_RUNTIME_DIR}/b":       "/run/test/b",
		"${XDG_STATE_HOME}/s":        filepath.Join(home, "state") + "/s",
		"${XDG_CONFIG_HOME}":         filepath.Join(home, "config"),
		"literal $HOME and ~user":    "literal $HOME and ~user",
		"a~b":                        "a~b",
		"price $5 {not} a variable":  "price $5 {not} a variable",
		"${HOME}${HOME}":             home + home,
		"${CONFIG_DIR}/scripts/x.sh": "/etc/cfg/scripts/x.sh",
	} {
		if got, err := expand(in, "/etc/cfg", ""); err != nil || got != want {
			t.Errorf("expand(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"${NOPE}", "${HOME", "${}", "${home}"} {
		if _, err := expand(in, "/etc/cfg", ""); err == nil {
			t.Errorf("expand(%q) accepted", in)
		}
	}
	t.Setenv("XDG_RUNTIME_DIR", "")
	if got, _ := expand("${XDG_RUNTIME_DIR}", "", ""); got != "/run/user/"+strconv.Itoa(uid) {
		t.Errorf("runtime default: %q", got)
	}
}

func TestTemplatedApp(t *testing.T) {
	base := installation(t)
	home := os.Getenv("HOME")
	put(t, base, "apps.d/tpl.yml", `description: templated
exec: /usr/bin/env
profiles: [mine]
env: {WHERE: "${HOME}/w", PLAIN: "$HOME ~", CFG: "${CONFIG_DIR}/scripts"}
properties: ["ReadWritePaths=${XDG_STATE_HOME}/out"]
`)
	put(t, base, "profiles.d/mine.conf", "[Service]\nBindReadOnlyPaths=${HOME}/ro:/ro\nEnvironment=A=${UID}\nBindReadOnlyPaths=${CONFIG_DIR}/scripts\n")
	// A relative --config path still gives an absolute ${CONFIG_DIR}.
	t.Chdir(filepath.Dir(base))
	cfg, err := LoadConfig(filepath.Base(base))
	if err != nil {
		t.Fatal(err)
	}
	app := cfg.Apps["tpl"]
	if app.Env["WHERE"] != home+"/w" || app.Env["PLAIN"] != "$HOME ~" || app.Env["CFG"] != base+"/scripts" {
		t.Fatalf("not expanded: %+v", app)
	}
	want := []string{"BindReadOnlyPaths=" + home + "/ro:/ro", "Environment=A=" + strconv.Itoa(os.Getuid()), "BindReadOnlyPaths=" + base + "/scripts", "ReadWritePaths=" + filepath.Join(home, "state") + "/out"}
	if got := app.SystemdProperties(); !slices.Equal(got, want) {
		t.Fatalf("properties: %q, want %q", got, want)
	}
	put(t, base, "apps.d/tpl.yml", "description: x\nexec: ${NOPE}/x\nprofiles: [mine]\n")
	if _, err := LoadConfig(base); err == nil || !strings.Contains(err.Error(), "NOPE") {
		t.Fatalf("unknown variable accepted: %v", err)
	}
}
