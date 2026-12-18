package gw

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// testApp is a minimal valid application definition.
const testApp = `description: Print the kernel name and version
exec: /usr/bin/uname
args: ["-sr"]
profiles: [strict]
`

func TestInit(t *testing.T) {
	base := installation(t)
	cfg, err := LoadConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Apps) != 1 || cfg.Apps["system-info"] == nil || len(cfg.tokens) != 1 {
		t.Fatalf("unexpected first run")
	}
	for _, name := range []string{"tokens", "tokens/local", "config.yml", "apps.d", "profiles.d", "apps.d/system-info.yml", "schemas/config.schema.json", "schemas/app.schema.json"} {
		st, err := os.Stat(filepath.Join(base, name))
		if err != nil || st.Mode().Perm()&0077 != 0 {
			t.Errorf("not private: %s", name)
		}
	}
	token := readFile(t, filepath.Join(base, "tokens/local"))
	if len(token) != 65 {
		t.Fatal("wrong token length")
	}
	if err := os.Rename(filepath.Join(base, "apps.d/system-info.yml"), filepath.Join(base, "apps.d/system-info.disabled.yml")); err != nil {
		t.Fatal(err)
	}
	if res, err := Init(base); err != nil || res != nil {
		t.Fatalf("initialized twice: %v %v", res, err)
	}
	cfg, err = LoadConfig(base)
	if err != nil || len(cfg.Apps) != 0 || readFile(t, filepath.Join(base, "tokens/local")) != token {
		t.Fatalf("unexpected regeneration: %v", err)
	}
	partial := t.TempDir()
	put(t, partial, "tokens/local", "existing")
	if _, err := Init(partial); err == nil || readFile(t, filepath.Join(partial, "tokens/local")) != "existing" {
		t.Fatal("partial install accepted")
	}
}

// listen defaults to loopback, takes any numeric IP, and the client URL
// replaces a wildcard with the loopback address of its family.
func TestListenAddresses(t *testing.T) {
	for _, tt := range []struct{ listen, addrs, url string }{
		{"", "127.0.0.1:8765", "http://127.0.0.1:8765"},
		{"listen: [127.0.0.1, 192.168.1.5, '::1']", "127.0.0.1:8765 192.168.1.5:8765 [::1]:8765", "http://127.0.0.1:8765"},
		{"listen: [0.0.0.0]", "0.0.0.0:8765", "http://127.0.0.1:8765"},
		{"listen: ['::']", "[::]:8765", "http://[::1]:8765"},
	} {
		base := installation(t)
		put(t, base, "config.yml", strings.Replace(starter(t, "config.yml"), "listen: [127.0.0.1]", tt.listen, 1))
		cfg, err := LoadConfig(base)
		if err != nil {
			t.Fatalf("%q: %v", tt.listen, err)
		}
		if got := strings.Join(cfg.Addrs(), " "); got != tt.addrs || cfg.URL() != tt.url {
			t.Errorf("%q: addrs %q url %q, want %q %q", tt.listen, got, cfg.URL(), tt.addrs, tt.url)
		}
	}
}

func TestConfigRejects(t *testing.T) {
	for _, tt := range []struct{ file, text string }{
		{"config.yml", starter(t, "config.yml") + "typo: 1"}, {"config.yml", starter(t, "config.yml") + "max_running: 20"}, {"config.yml", starter(t, "config.yml") + "---\n{}"}, {"config.yml", "{"}, {"config.yml", ""},
		{"config.yml", strings.Replace(starter(t, "config.yml"), "listen: [127.0.0.1]", "listen: 127.0.0.1:8765", 1)},
		{"config.yml", strings.Replace(starter(t, "config.yml"), "listen: [127.0.0.1]", "listen: []", 1)},
		{"config.yml", strings.Replace(starter(t, "config.yml"), "listen: [127.0.0.1]", "listen: [127.0.0.1:8765]", 1)},
		{"config.yml", strings.Replace(starter(t, "config.yml"), "listen: [127.0.0.1]", "listen: [localhost]", 1)},
		{"config.yml", strings.Replace(starter(t, "config.yml"), "listen: [127.0.0.1]", "listen: [127.0.0.1, 127.0.0.1]", 1)},
		{"config.yml", strings.Replace(starter(t, "config.yml"), "port: 8765", "port: 0", 1)},
		{"config.yml", strings.Replace(starter(t, "config.yml"), "port: 8765", "", 1)},
		{"config.yml", strings.Replace(starter(t, "config.yml"), "max_running: 4", "max_running: 0", 1)}, {"config.yml", strings.Replace(starter(t, "config.yml"), "default_wait: 3s", "default_wait: 35s", 1)},
		{"config.yml", "stop_timeout: 120s\n" + starter(t, "config.yml")},
		{"config.yml", starter(t, "config.yml") + "  other: {apps: []}"}, {"config.yml", starter(t, "config.yml") + "  ../other: {apps: []}"}, {"config.yml", starter(t, "config.yml") + "  other: {token_file: token, apps: []}"},
		{"config.yml", strings.Replace(starter(t, "config.yml"), "system-info", "../other", 1)}, {"config.yml", strings.Split(starter(t, "config.yml"), "clients:")[0] + "clients: {}"},
		{"apps.d/invalid.yml", testApp + "params: {x: {type: int, flag: -x, unexpected: 2}}"},
		{"apps.d/invalid.yml", testApp + "params: {x: {type: file, flag: -x}}"}, {"apps.d/invalid.yml", testApp + "network: host"}, {"apps.d/invalid.yml", testApp + "filesystem: {}"}, {"apps.d/invalid.yml", testApp + "params: [a]"}, {"apps.d/invalid.yml", testApp + "params: {1: {}}"},
		{"apps.d/invalid.yml", strings.Replace(testApp, "strict", "missing", 1)}, {"apps.d/bad name.yml", testApp}, {"tokens/local", "abc"}, {"profiles.d/strict.conf", "MemoryMax=${NOPE}"},
	} {
		t.Run(tt.file, func(t *testing.T) {
			base := installation(t)
			put(t, base, tt.file, tt.text)
			if _, err := LoadConfig(base); err == nil {
				t.Fatalf("accepted %s", tt.text)
			}
		})
	}
	base := installation(t)
	if err := os.Chmod(filepath.Join(base, "tokens/local"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(base); err == nil {
		t.Error("world-readable token accepted")
	}
}

func TestMinFreeMemory(t *testing.T) {
	for in, want := range map[string]uint64{"": 0, "0": 0, "512M": 512 << 20, "2G": 2 << 30} {
		if got, err := parseSize(in); err != nil || got != want {
			t.Errorf("parseSize(%q) = %d, %v", in, got, err)
		}
	}
	for _, bad := range []string{"1", "5K", "-1G", "1.5G", "G", "08M", "99999999G", " 1G"} {
		if _, err := parseSize(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	base := installation(t)
	put(t, base, "config.yml", "min_free_memory: 1x\n"+starter(t, "config.yml"))
	if _, err := LoadConfig(base); err == nil {
		t.Error("bad global value accepted")
	}
	put(t, base, "config.yml", "min_free_memory: 1G\n"+starter(t, "config.yml"))
	put(t, base, "apps.d/a.yml", "description: a\nexec: /usr/bin/uname\nprofiles: [strict]\nmin_free_memory: bad\n")
	if _, err := LoadConfig(base); err == nil {
		t.Error("bad app value accepted")
	}
	put(t, base, "apps.d/a.yml", "description: a\nexec: /usr/bin/uname\nprofiles: [strict]\nmin_free_memory: \"0\"\n")
	cfg, err := LoadConfig(base)
	if err != nil || cfg.minFree(cfg.Apps["a"]) != 0 || cfg.minFree(cfg.Apps["system-info"]) != 1<<30 {
		t.Fatal("floors not applied", err)
	}
}

func TestFlagsKeepAdministratorOrder(t *testing.T) {
	base := installation(t)
	put(t, base, "apps.d/ord.yml", "description: x\nexec: /usr/bin/env\nparams:\n  zeta: {type: int, flag: -z}\n  alpha: {type: int, flag: -a}\n  mid: {type: int, flag: -m}\n")
	cfg, err := LoadConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	inv, err := buildJSON(cfg.Apps["ord"], []byte(`{"alpha":1,"mid":2,"zeta":3}`))
	if want := []string{"/usr/bin/env", "-z", "3", "-a", "1", "-m", "2"}; err != nil || !slices.Equal(inv.Argv, want) {
		t.Fatalf("%q %v; want %q", inv.Argv, err, want)
	}
}

func TestConfigRejectsUntrustedPermissions(t *testing.T) {
	for _, name := range []string{".", "config.yml", "apps.d", "profiles.d", "tokens", "tokens/local", "apps.d/system-info.yml"} {
		for _, mode := range []os.FileMode{0770, 0707, 0775, 0666} {
			t.Run(name+"/"+mode.String(), func(t *testing.T) {
				base := installation(t)
				path := filepath.Join(base, name)
				if info, err := os.Stat(path); err != nil {
					t.Skip(err)
				} else if info.IsDir() {
					mode |= 0700
				} else {
					mode &^= 0111
				}
				if err := os.Chmod(path, mode); err != nil {
					t.Fatal(err)
				}
				_, err := LoadConfig(base)
				if err == nil || !strings.Contains(err.Error(), path) {
					t.Fatalf("mode %v accepted or error does not name the path: %v", mode, err)
				}
			})
		}
	}
}

func TestInitIgnoresUmask(t *testing.T) {
	old := syscall.Umask(0)
	defer syscall.Umask(old)
	base := filepath.Join(t.TempDir(), "a", "cfg")
	isolate(t)
	if _, err := Init(base); err != nil {
		t.Fatal(err)
	}
	filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
		info, _ := d.Info()
		if info.Mode().Perm()&0077 != 0 {
			t.Errorf("%s has mode %v", p, info.Mode().Perm())
		}
		if strings.HasSuffix(p, ".sh") && info.Mode().Perm() != 0700 {
			t.Errorf("script %s has mode %v, want 0700", p, info.Mode().Perm())
		}
		return nil
	})
	if _, err := LoadConfig(base); err != nil {
		t.Fatal(err)
	}
}

func TestMisnamedYamlSettingsRefused(t *testing.T) {
	base := t.TempDir()
	put(t, base, "config.yaml", "listen: 127.0.0.1:1\n")
	for name, fn := range map[string]func() error{
		"load": func() error { _, err := LoadConfig(base); return err },
		"init": func() error { _, err := Init(base); return err },
	} {
		if err := fn(); err == nil || !strings.Contains(err.Error(), "rename config.yaml to config.yml") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestMisnamedYamlAppRefused(t *testing.T) {
	for _, file := range []string{"a.yaml"} {
		base := installation(t)
		put(t, base, "apps.d/"+file, testApp)
		if _, err := LoadConfig(base); err == nil || !strings.Contains(err.Error(), "rename "+file+" to a.") {
			t.Errorf("%s: %v", file, err)
		}
	}
}

func bundleApp(exec string) string {
	return "description: b\nexec: " + exec + "\nprofiles: [strict]\n"
}

func TestBundleLoads(t *testing.T) {
	base := installation(t)
	put(t, base, "apps.d/b/b.yml", bundleApp("${APP_DIR}/run.sh")+"properties: [\"BindPaths=${APP_DIR}/data\"]\nenv: {HERE: \"${APP_DIR}\"}\nargs: [\"${APP_DIR}/x\"]\n")
	put(t, base, "apps.d/b/run.sh", "#!/bin/sh\n")
	cfg, err := LoadConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	abs, _ := filepath.Abs(base)
	dir := filepath.Join(abs, "apps.d/b")
	app := cfg.Apps["b"]
	if app == nil || app.Exec != dir+"/run.sh" || app.AppDir != dir || app.Env["HERE"] != dir || app.Args[0] != dir+"/x" {
		t.Fatalf("%+v", app)
	}
	props := app.SystemdProperties()
	n := len(props)
	if !slices.Contains(props, "BindPaths="+dir+"/data") || props[n-2] != "BindReadOnlyPaths="+dir+"/run.sh" || props[n-1] != "ExecPaths="+dir+"/run.sh" {
		t.Fatalf("%q", props)
	}
	inv, err := BuildInvocation(app, nil)
	if err != nil || inv.Env["APP_DIR"] != dir {
		t.Fatalf("%v %v", inv, err)
	}
}

func TestBundleNameMismatch(t *testing.T) {
	for _, file := range []string{"b/c.yml", "foobar/other.yml", "b.disabled/c.yml"} {
		base := installation(t)
		put(t, base, "apps.d/"+file, bundleApp("/usr/bin/env"))
		if file == "b.disabled/c.yml" {
			if _, err := LoadConfig(base); err != nil {
				t.Errorf("%s: disabled bundle must not be checked: %v", file, err)
			}
			continue
		}
		if _, err := LoadConfig(base); err == nil {
			t.Errorf("%s accepted", file)
		}
	}
}

func TestDuplicateApp(t *testing.T) {
	for _, pair := range [][2]string{{"b.yml", "b/b.yml"}, {"b.yml", "b.disabled.yml"}, {"b/b.yml", "b.disabled/b.yml"}, {"b.disabled.yml", "b.disabled/b.yml"}} {
		base := installation(t)
		put(t, base, "apps.d/"+pair[0], bundleApp("/usr/bin/env"))
		put(t, base, "apps.d/"+pair[1], bundleApp("/usr/bin/env"))
		if _, err := LoadConfig(base); err == nil || !strings.Contains(err.Error(), "twice") {
			t.Errorf("%v: %v", pair, err)
		}
	}
}

func TestDisabledSkipped(t *testing.T) {
	base := installation(t)
	put(t, base, "apps.d/x.disabled.yml", "{")
	put(t, base, "apps.d/y.disabled/y.yml", "{")
	put(t, base, "config.yml", strings.Replace(starter(t, "config.yml"), "apps: [system-info]", "apps: [system-info, x]", 1))
	cfg, err := LoadConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(cfg.Disabled, "x") || !slices.Contains(cfg.Disabled, "y") || !slices.IsSorted(cfg.Disabled) || cfg.Apps["x"] != nil {
		t.Fatalf("%v", cfg.Disabled)
	}
	problems := strings.Join(cfg.Problems(), "\n")
	for _, want := range []string{"client local: grants disabled app x"} {
		if !strings.Contains(problems, want) {
			t.Errorf("missing %q in %s", want, problems)
		}
	}
	if strings.Contains(problems, "grants disabled app y") || strings.Contains(problems, "app x: disabled") || strings.Contains(problems, "app y: disabled") {
		t.Error(problems)
	}
}

func TestAppDirOutsideBundle(t *testing.T) {
	base := installation(t)
	put(t, base, "apps.d/f.yml", bundleApp("${APP_DIR}/run.sh"))
	if _, err := LoadConfig(base); err == nil || !strings.Contains(err.Error(), "only known in a bundle") {
		t.Fatalf("flat exec: %v", err)
	}
	put(t, base, "apps.d/f.yml", bundleApp("/usr/bin/env")+"properties: [\"BindPaths=${APP_DIR}\"]\n")
	if _, err := LoadConfig(base); err == nil || !strings.Contains(err.Error(), "only known in a bundle") {
		t.Fatalf("flat properties: %v", err)
	}
	put(t, base, "apps.d/f.yml", bundleApp("/usr/bin/env")+"args: [\"${APP_DIR}\"]\n")
	if _, err := LoadConfig(base); err == nil {
		t.Fatal("flat args accepted")
	}
	put(t, base, "apps.d/f.yml", bundleApp("/usr/bin/env"))
	put(t, base, "profiles.d/p.conf", "BindPaths=${APP_DIR}\n")
	if _, err := LoadConfig(base); err == nil || !strings.Contains(err.Error(), "only known in a bundle") {
		t.Fatalf("profile: %v", err)
	}
}

func TestExecOutsideBundleNoMount(t *testing.T) {
	base := installation(t)
	put(t, base, "apps.d/b/b.yml", bundleApp("${APP_DIR}/../x.sh"))
	cfg, err := LoadConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range cfg.Apps["b"].SystemdProperties() {
		if strings.HasPrefix(p, "ExecPaths=") && strings.Contains(p, "x.sh") || strings.HasPrefix(p, "BindReadOnlyPaths=") && strings.Contains(p, "x.sh") {
			t.Fatalf("mounted %s", p)
		}
	}
}

func TestBundleBadPath(t *testing.T) {
	isolate(t)
	for _, name := range []string{"c:fg", "c fg"} {
		base := filepath.Join(t.TempDir(), name)
		if _, err := Init(base); err != nil {
			t.Fatal(err)
		}
		put(t, base, "apps.d/b/b.yml", bundleApp("${APP_DIR}/run.sh"))
		put(t, base, "apps.d/b/run.sh", "#!/bin/sh\n")
		if _, err := LoadConfig(base); err == nil {
			t.Errorf("%q accepted", name)
		}
	}
}

func TestBundleExecSymlinkRefused(t *testing.T) {
	base := installation(t)
	put(t, base, "apps.d/b/b.yml", bundleApp("${APP_DIR}/run.sh"))
	if err := os.Symlink("/usr/bin/env", filepath.Join(base, "apps.d/b/run.sh")); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(base); err == nil {
		t.Fatal("symlinked exec accepted")
	}
}

func TestBundleFolderSymlinkRefused(t *testing.T) {
	base := installation(t)
	put(t, base, "elsewhere/b.yml", bundleApp("/usr/bin/env"))
	if err := os.Symlink(filepath.Join(base, "elsewhere"), filepath.Join(base, "apps.d/b")); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(base); err == nil {
		t.Fatal("symlinked bundle accepted")
	}
}

func TestBundleSubfolderTrust(t *testing.T) {
	base := installation(t)
	put(t, base, "apps.d/b/b.yml", bundleApp("${APP_DIR}/bin/run.sh"))
	put(t, base, "elsewhere/run.sh", "#!/bin/sh\n")
	if err := os.Symlink(filepath.Join(base, "elsewhere"), filepath.Join(base, "apps.d/b/bin")); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(base); err == nil {
		t.Fatal("symlinked subfolder accepted")
	}
	if err := os.Remove(filepath.Join(base, "apps.d/b/bin")); err != nil {
		t.Fatal(err)
	}
	put(t, base, "apps.d/b/bin/run.sh", "#!/bin/sh\n")
	if _, err := LoadConfig(base); err != nil {
		t.Fatalf("plain subfolder: %v", err)
	}
	for _, mode := range []os.FileMode{0777, 0775} {
		if err := os.Chmod(filepath.Join(base, "apps.d/b/bin"), mode); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(base); err == nil {
			t.Fatalf("mode %o subfolder accepted", mode)
		}
	}
}

func TestArgsOnlyAppDir(t *testing.T) {
	base := installation(t)
	put(t, base, "apps.d/f.yml", bundleApp("/usr/bin/env")+"args: ['echo ${x} ~/y ${HOME}']\n")
	cfg, err := LoadConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Apps["f"].Args[0]; got != "echo ${x} ~/y ${HOME}" {
		t.Fatalf("args changed: %q", got)
	}
}

func TestHiddenAndDisabledSymlinkEntries(t *testing.T) {
	base := installation(t)
	put(t, base, "apps.d/.git/config", "x")
	put(t, base, "elsewhere/q.yml", "{")
	if err := os.Symlink(filepath.Join(base, "elsewhere"), filepath.Join(base, "apps.d/q.disabled")); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(cfg.Disabled, "q") || slices.Contains(cfg.Disabled, ".git") {
		t.Fatalf("%v", cfg.Disabled)
	}
}
