package gw

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/KopiasCsaba/ai-command-gateway/examples"
	"go.yaml.in/yaml/v3"
)

// Limits and timeouts, in one place.
const (
	maxBody        = 256 << 10        // run request body
	maxWait        = 30 * time.Second // ?wait= and default_wait
	opTimeout      = 30 * time.Second // one systemd call made for a job
	queryTimeout   = 5 * time.Second  // logs, memory, manager check
	outputLimit    = 64 << 10         // log page returned to a client
	journalLimit   = 1 << 20          // raw journalctl output behind one page
	requestTimeout = 2 * time.Minute  // one HTTP request, including a wait
	// ShutdownGrace is how long in-flight requests may finish after SIGINT/SIGTERM.
	ShutdownGrace = 10 * time.Second
)

var identifier = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

type Client struct {
	Apps              []string `yaml:"apps"`
	RequestsPerMinute *int     `yaml:"requests_per_minute"`
	// RequireCaller makes every run request of this client carry a caller
	// with starter and description.
	RequireCaller bool `yaml:"require_caller"`
	// SkillFiles are the SKILL.md paths serve writes for this client on every
	// start (~ and ${VARS} expanded; absolute after expansion).
	SkillFiles []string `yaml:"skill_files"`
}
type Config struct {
	// Listen holds the IP addresses to listen on (default 127.0.0.1); Port
	// is shared by all of them.
	Listen      ListenAddrs `yaml:"listen"`
	Port        int         `yaml:"port"`
	MaxRunning  int         `yaml:"max_running"`
	MaxHistory  int         `yaml:"max_history"`
	DefaultWait Duration    `yaml:"default_wait"`
	// MinFreeMemory ("512M", "2G"; empty or "0" = off) refuses new jobs while
	// MemAvailable is lower. An app may set its own value.
	MinFreeMemory string              `yaml:"min_free_memory"`
	MinFreeBytes  uint64              `yaml:"-"`
	Clients       map[string]Client   `yaml:"clients"`
	Apps          map[string]*App     `yaml:"-"`
	Profiles      map[string][]string `yaml:"-"`
	Disabled      []string            `yaml:"-"` // apps switched off by name, sorted
	Dir           string              `yaml:"-"` // configuration directory
	File          string              `yaml:"-"` // the settings file
	tokens        map[[32]byte]string
}

// locate maps a settings file or a configuration directory to both.
func locate(path string) (file, dir string) {
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		return filepath.Join(path, SettingsFile), path
	}
	return path, filepath.Dir(path)
}

// Layout of a configuration directory.
const (
	AppsDir      = "apps.d"
	ProfilesDir  = "profiles.d"
	TokensDir    = "tokens"
	SettingsFile = "config.yml"
	StarterOwner = "local"
	// BaselineProfile is the profile check expects first in every app.
	BaselineProfile = "strict"
)

// Initialized describes a starter configuration written by Init.
type Initialized struct {
	Dir, Client, Token, URL string
}

// Init writes the embedded starter set into dir (created if needed) with a
// fresh token for the starter client. An existing config.yml means the
// installation is already set up: nothing is touched and (nil, nil) returns.
// Any other leftover entry without config.yml is refused, so a missing file
// never resets access controls.
func Init(dir string) (*Initialized, error) {
	if _, err := os.Lstat(filepath.Join(dir, SettingsFile)); !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := misnamedSettings(filepath.Join(dir, SettingsFile)); err != nil {
		return nil, err
	}
	for _, name := range []string{TokensDir, AppsDir, ProfilesDir} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("missing %s but %s may already exist in %s; refusing to reinitialize", SettingsFile, name, dir)
		}
	}
	// MkdirAll is subject to umask and may create group-writable parents;
	// the directory itself is chmodded only when this call created it.
	_, statErr := os.Stat(dir)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if statErr != nil {
		if err := os.Chmod(dir, 0700); err != nil {
			return nil, err
		}
	}
	var token [32]byte
	rand.Read(token[:])
	res := &Initialized{Dir: dir, Client: StarterOwner, Token: hex.EncodeToString(token[:])}
	write := func(name string, data []byte) error {
		// The embedded files carry no mode: scripts of bundles must be runnable.
		mode := os.FileMode(0600)
		if strings.HasSuffix(name, ".sh") {
			mode = 0700
		}
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		if sub := filepath.Dir(path); sub != dir {
			if err := os.Chmod(sub, 0700); err != nil {
				return err
			}
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, mode)
		if err != nil {
			return err
		}
		if err := f.Chmod(mode); err != nil {
			f.Close()
			return err
		}
		_, err = f.Write(data)
		return errors.Join(err, f.Close())
	}
	if err := write(filepath.Join(TokensDir, StarterOwner), []byte(res.Token+"\n")); err != nil {
		return nil, err
	}
	err := fs.WalkDir(examples.Files, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := examples.Files.ReadFile(name)
		if err != nil {
			return err
		}
		return write(name, data)
	})
	if err != nil {
		return nil, err
	}
	cfg, err := readSettings(dir)
	if err != nil {
		return nil, err
	}
	res.URL = cfg.URL()
	return res, nil
}

// Duration is a time.Duration written in YAML as a string such as "30s"; a bare
// number is rejected rather than read as nanoseconds.
type Duration time.Duration

func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	if n.ShortTag() != "!!str" {
		return fmt.Errorf("line %d: expected a duration such as \"30s\", got %s", n.Line, n.ShortTag())
	}
	v, err := time.ParseDuration(n.Value)
	if err != nil {
		return fmt.Errorf("line %d: %w", n.Line, err)
	}
	*d = Duration(v)
	return nil
}

// decodeYAML decodes exactly one YAML document, rejecting unknown keys.
func decodeYAML(data []byte, dst any) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return errors.New("empty file")
		}
		return err
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); err != io.EOF {
		return errors.New("expected exactly one YAML document")
	}
	return nil
}

// paramOrder returns the parameter names of an app definition in the order
// the administrator wrote them (a Go map forgets it).
func paramOrder(data []byte) []string {
	var doc struct {
		Params yaml.Node `yaml:"params"`
	}
	yaml.Unmarshal(data, &doc)
	var names []string
	for i := 0; i+1 < len(doc.Params.Content); i += 2 {
		names = append(names, doc.Params.Content[i].Value)
	}
	return names
}

// checkTrusted refuses a configuration path that someone other than the
// current user could modify: it holds access policy and commands to run.
func checkTrusted(path string, info os.FileInfo) error {
	if info.Mode().Perm()&0022 != 0 {
		return fmt.Errorf("%s is writable by group or others (fix: chmod go-w %s)", path, path)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("%s is not owned by the current user (uid %d; fix: chown it)", path, os.Geteuid())
	}
	return nil
}

// checkTrustedPath applies checkTrusted to path; directories are followed
// through a symlink, files are not.
func checkTrustedPath(path string, dir bool) error {
	stat := os.Lstat
	if dir {
		stat = os.Stat
	}
	info, err := stat(path)
	if err != nil {
		return err
	}
	return checkTrusted(path, info)
}

func readDefinitions(dir, suffix string, load func(string, []byte) error) error {
	if err := checkTrustedPath(dir, true); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name, ok := strings.CutSuffix(entry.Name(), suffix)
		if !ok {
			continue
		}
		if !identifier.MatchString(name) || !entry.Type().IsRegular() {
			return fmt.Errorf("invalid definition: %s", entry.Name())
		}
		if err := checkTrustedPath(filepath.Join(dir, entry.Name()), false); err != nil {
			return err
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return err
		}
		if err := load(name, data); err != nil {
			return fmt.Errorf("%s: %w", entry.Name(), err)
		}
	}
	return nil
}

// misnamedSettings refuses a config.yaml next to the expected config.yml, so a
// misnamed settings file is reported instead of looking like an empty installation.
func misnamedSettings(file string) error {
	if filepath.Base(file) != SettingsFile {
		return nil
	}
	misnamed := strings.TrimSuffix(file, ".yml") + ".yaml"
	if _, err := os.Lstat(misnamed); err == nil {
		return fmt.Errorf("%s: rename %s to %s", misnamed, filepath.Base(misnamed), filepath.Base(file))
	}
	return nil
}

// readApps loads the apps of dir. An entry is NAME.yml (flat), NAME/NAME.yml
// (bundle, appDir is the folder), or either with ".disabled" after NAME, which
// is recorded and otherwise never looked at. Defining a name twice is an error.
func readApps(dir string, load func(name, appDir string, data []byte) error) (disabled []string, err error) {
	if err := checkTrustedPath(dir, true); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	type shape struct{ entry, name, appDir string }
	var enabled []shape
	seen := map[string]string{}
	add := func(name, entry string, off bool) error {
		if !identifier.MatchString(name) {
			return fmt.Errorf("invalid definition: %s", entry)
		}
		if prev, dup := seen[name]; dup {
			return fmt.Errorf("app %s defined twice: %s and %s", name, prev, entry)
		}
		seen[name] = entry
		if off {
			disabled = append(disabled, name)
		}
		return nil
	}
	for _, e := range entries {
		n := e.Name()
		if strings.HasPrefix(n, ".") {
			continue
		}
		if err := misnamedApp(n); err != nil {
			return nil, err
		}
		path := filepath.Join(dir, n)
		isDir := e.IsDir()
		if e.Type()&os.ModeSymlink != 0 {
			if info, err := os.Stat(path); err == nil && info.IsDir() {
				if !strings.HasSuffix(n, ".disabled") {
					return nil, fmt.Errorf("%s: a bundle folder must not be a symlink", n)
				}
				isDir = true // disabled: recorded, never inspected
			}
		}
		switch {
		case isDir:
			name, off := strings.CutSuffix(n, ".disabled")
			if err := add(name, n+"/", off); err != nil {
				return nil, err
			}
			if !off {
				enabled = append(enabled, shape{n + "/" + name + ".yml", name, path})
			}
		case strings.HasSuffix(n, ".yml"):
			name, off := strings.CutSuffix(strings.TrimSuffix(n, ".yml"), ".disabled")
			if err := add(name, n, off); err != nil {
				return nil, err
			}
			if !off {
				if !e.Type().IsRegular() {
					return nil, fmt.Errorf("invalid definition: %s", n)
				}
				enabled = append(enabled, shape{n, name, ""})
			}
		}
	}
	for _, s := range enabled {
		file := filepath.Join(dir, s.entry)
		if s.appDir != "" {
			if err := checkTrustedPath(s.appDir, true); err != nil {
				return nil, err
			}
			if strings.ContainsFunc(s.appDir, func(r rune) bool { return r == ':' || unicode.IsSpace(r) || unicode.IsControl(r) }) {
				return nil, fmt.Errorf("%s: bundle path %q must not contain ':', whitespace or control characters", s.entry, s.appDir)
			}
			info, err := os.Lstat(file)
			if err != nil {
				return nil, fmt.Errorf("%s: a bundle needs %s inside its folder: %w", s.name+"/", s.name+".yml", errors.Unwrap(err))
			}
			if !info.Mode().IsRegular() {
				return nil, fmt.Errorf("invalid definition: %s", s.entry)
			}
		}
		if err := checkTrustedPath(file, false); err != nil {
			return nil, err
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		if err := load(s.name, s.appDir, data); err != nil {
			return nil, fmt.Errorf("%s: %w", s.entry, err)
		}
	}
	slices.Sort(disabled)
	return disabled, nil
}

// misnamedApp refuses an apps.d entry named .yaml, which would otherwise be ignored.
func misnamedApp(n string) error {
	if name, ok := strings.CutSuffix(n, ".yaml"); ok {
		return fmt.Errorf("%s: rename %s to %s.yml", n, n, name)
	}
	return nil
}

// Client commands need only the listener and their chosen credential. A bad
// edit in a pending app definition must not prevent stopping a running job.
func readSettings(path string) (*Config, error) {
	file, dir := locate(path)
	cfg := &Config{Apps: map[string]*App{}, Profiles: map[string][]string{}, tokens: map[[32]byte]string{}, Dir: dir, File: file}
	raw, err := os.ReadFile(file)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if lerr := misnamedSettings(file); lerr != nil {
				return nil, lerr
			}
		}
		return nil, err
	}
	if err := decodeYAML(raw, cfg); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Base(file), err)
	}
	if cfg.Listen == nil {
		cfg.Listen = ListenAddrs{netip.MustParseAddr("127.0.0.1")}
	}
	if len(cfg.Listen) == 0 {
		return nil, errors.New("listen needs at least one IP address")
	}
	if cfg.Port < 1 || cfg.Port > 65535 {
		return nil, errors.New("port must be between 1 and 65535")
	}
	return cfg, nil
}

// ListenAddrs is the listen setting: a YAML list of numeric IP addresses.
type ListenAddrs []netip.Addr

func (l *ListenAddrs) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.SequenceNode {
		return fmt.Errorf("line %d: listen must be a list of IP addresses such as [127.0.0.1]; set the port with port:", n.Line)
	}
	addrs := ListenAddrs{}
	for _, item := range n.Content {
		addr, err := netip.ParseAddr(item.Value)
		if item.Kind != yaml.ScalarNode || err != nil {
			return fmt.Errorf("line %d: listen entries must be numeric IP addresses without a port, got %q", item.Line, item.Value)
		}
		if slices.Contains(addrs, addr) {
			return fmt.Errorf("line %d: listen address %s repeated", item.Line, addr)
		}
		addrs = append(addrs, addr)
	}
	*l = addrs
	return nil
}

// Addrs returns the host:port pairs to listen on.
func (c *Config) Addrs() []string {
	out := make([]string, len(c.Listen))
	for i, addr := range c.Listen {
		out[i] = netip.AddrPortFrom(addr, uint16(c.Port)).String()
	}
	return out
}

// URL is the base URL printed for clients: the first listen address, with a
// wildcard address replaced by the loopback address of its family.
func (c *Config) URL() string {
	addr := c.Listen[0]
	if addr.Is4() && addr.IsUnspecified() {
		addr = netip.MustParseAddr("127.0.0.1")
	} else if addr.IsUnspecified() {
		addr = netip.IPv6Loopback()
	}
	return "http://" + netip.AddrPortFrom(addr, uint16(c.Port)).String()
}

// Token returns the token of client name from the configuration's tokens directory.
func (c *Config) Token(name string) (string, error) { return readToken(c.Dir, name) }

// readToken returns the token of a client from tokens/NAME in dir.
func readToken(dir, name string) (string, error) {
	if !identifier.MatchString(name) {
		return "", errors.New("invalid client name")
	}
	path := filepath.Join(dir, TokensDir, name)
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return "", fmt.Errorf("%s must be a private regular file (chmod 600)", path)
	}
	if err := checkTrusted(path, info); err != nil {
		return "", err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	token := strings.TrimSuffix(string(data), "\n")
	if b, err := hex.DecodeString(token); err != nil || len(b) != 32 {
		return "", fmt.Errorf("%s: expected 64 hex characters", path)
	}
	return token, nil
}

func LoadConfig(path string) (*Config, error) {
	cfg, err := readSettings(path)
	if err != nil {
		return nil, err
	}
	for _, p := range []struct {
		path string
		dir  bool
	}{{cfg.Dir, true}, {cfg.File, false}, {filepath.Join(cfg.Dir, TokensDir), true}} {
		if err := checkTrustedPath(p.path, p.dir); err != nil {
			return nil, err
		}
	}
	base, err := filepath.Abs(cfg.Dir)
	if err != nil {
		return nil, err
	}
	if cfg.MaxRunning < 1 || cfg.MaxRunning > 64 || cfg.MaxHistory < 1 || cfg.MaxHistory > 10000 || cfg.DefaultWait < 0 || cfg.DefaultWait > Duration(maxWait) {
		return nil, errors.New("max_running must be 1..64, max_history 1..10000, default_wait 0..30s")
	}
	if cfg.MinFreeBytes, err = parseSize(cfg.MinFreeMemory); err != nil {
		return nil, fmt.Errorf("min_free_memory: %w", err)
	}
	err = readDefinitions(filepath.Join(base, ProfilesDir), ".conf", func(name string, data []byte) error {
		lines, err := profileLines(string(data), base, "")
		cfg.Profiles[name] = lines
		return err
	})
	if err != nil {
		return nil, err
	}
	cfg.Disabled, err = readApps(filepath.Join(base, AppsDir), func(name, appDir string, data []byte) error {
		app := &App{AppDir: appDir}
		if err := decodeYAML(data, app); err != nil {
			return err
		}
		app.paramOrder = paramOrder(data)
		if err := expandApp(app, base); err != nil {
			return err
		}
		if app.properties, err = resolveProperties(app, cfg.Profiles, base); err != nil {
			return err
		}
		if err := mountBundleExec(app); err != nil {
			return err
		}
		if err := validateApp(app); err != nil {
			return err
		}
		if err := validateTest(app); err != nil {
			return err
		}
		if app.MinFreeMemory != "" {
			n, err := parseSize(app.MinFreeMemory)
			if err != nil {
				return fmt.Errorf("min_free_memory: %w", err)
			}
			app.MinFreeBytes = &n
		}
		cfg.Apps[name] = app
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(cfg.Clients) == 0 {
		return nil, errors.New("at least one client required")
	}
	skillOwners := map[string]string{}
	for _, owner := range slices.Sorted(maps.Keys(cfg.Clients)) {
		c := cfg.Clients[owner]
		if c.RequestsPerMinute != nil && (*c.RequestsPerMinute < 1 || *c.RequestsPerMinute > 6000) {
			return nil, fmt.Errorf("%s: requests_per_minute must be 1..6000", owner)
		}
		if !identifier.MatchString(owner) {
			return nil, fmt.Errorf("invalid client name %q", owner)
		}
		token, err := readToken(base, owner)
		if err != nil {
			return nil, err
		}
		hash := sha256.Sum256([]byte(token))
		if _, dup := cfg.tokens[hash]; dup {
			return nil, errors.New("each client needs a distinct token")
		}
		cfg.tokens[hash] = owner
		for _, app := range c.Apps {
			if !identifier.MatchString(app) {
				return nil, fmt.Errorf("%s: invalid grant %q", owner, app)
			}
		}
		if c.SkillFiles, err = skillPaths(c.SkillFiles, base); err != nil {
			return nil, fmt.Errorf("%s: skill_files: %w", owner, err)
		}
		for _, path := range c.SkillFiles {
			if other, dup := skillOwners[path]; dup {
				return nil, fmt.Errorf("%s: skill_files: %s is also listed by %s", owner, path, other)
			}
			skillOwners[path] = owner
		}
		cfg.Clients[owner] = c
	}
	return cfg, nil
}

// Owner returns the client name that owns the bearer token, or "" if unknown.
func (c *Config) Owner(token string) string {
	return c.tokens[sha256.Sum256([]byte(token))]
}

// Problems lists conditions that make a loaded configuration fail later
// (for example a missing executable). They do not prevent loading.
func (c *Config) Problems() []string {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(c.Apps)) {
		app := c.Apps[name]
		if len(app.Profiles) == 0 || app.Profiles[0] != BaselineProfile {
			out = append(out, fmt.Sprintf("app %s: does not list %s first, so it runs with less than the baseline confinement (an app without profiles runs unconfined as your user)", name, BaselineProfile))
		}
		for _, r := range app.removed {
			out = append(out, fmt.Sprintf("app %s: removes %s", name, r))
		}
		info, err := os.Stat(app.Exec)
		switch {
		case err != nil:
			out = append(out, fmt.Sprintf("app %s: executable %s: %v", name, app.Exec, errors.Unwrap(err)))
		case !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0:
			out = append(out, fmt.Sprintf("app %s: %s is not an executable file", name, app.Exec))
		default:
			if p := untrustedExec(app.Exec); p != "" {
				out = append(out, fmt.Sprintf("app %s: %s", name, p))
			}
		}
		for _, pname := range slices.Sorted(maps.Keys(app.Params)) {
			if env := app.Params[pname].Env; riskyEnv(env) {
				out = append(out, fmt.Sprintf("app %s: parameter %s sets %s, which changes how programs load or run: clients choose its value", name, pname, env))
			}
		}
	}
	for _, owner := range slices.Sorted(maps.Keys(c.Clients)) {
		for _, name := range c.Clients[owner].Apps {
			if slices.Contains(c.Disabled, name) {
				out = append(out, fmt.Sprintf("client %s: grants disabled app %s", owner, name))
			}
		}
		if len(c.Clients[owner].SkillFiles) == 0 {
			out = append(out, fmt.Sprintf("client %s: no skill_files, so no agent is given a skill file for this gateway automatically", owner))
		}
	}
	return out
}

// Environment variables read by the dynamic loader, shells or common
// interpreters; a client-chosen value for one can run the client's code.
var (
	riskyEnvNames    = []string{"PATH", "IFS", "ENV", "BASH_ENV", "SHELLOPTS", "BASHOPTS", "PS4", "CDPATH", "HOME", "SHELL", "GCONV_PATH", "GLIBC_TUNABLES", "LOCPATH", "NLSPATH", "HOSTALIASES", "RES_OPTIONS", "TMPDIR", "CLASSPATH", "JAVA_TOOL_OPTIONS", "_JAVA_OPTIONS", "JDK_JAVA_OPTIONS", "EDITOR", "VISUAL", "PAGER"}
	riskyEnvPrefixes = []string{"LD_", "BASH_FUNC_", "MALLOC_", "PYTHON", "PERL", "RUBY", "GEM_", "NODE_", "LUA_", "GIT_", "SSH_", "XDG_", "SYSTEMD_", "DBUS_"}
)

func riskyEnv(name string) bool {
	return slices.Contains(riskyEnvNames, name) ||
		slices.ContainsFunc(riskyEnvPrefixes, func(p string) bool { return strings.HasPrefix(name, p) })
}

// untrustedExec describes why someone other than root or the current user
// could replace the program at path (the resolved file or any directory
// above it), or returns "". A sticky directory such as /tmp is fine: others
// cannot rename or remove the entries in it they do not own.
func untrustedExec(path string) string {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return fmt.Sprintf("executable %s: %v", path, err)
	}
	real, _ = filepath.Abs(real)
	for p := real; ; p = filepath.Dir(p) {
		info, err := os.Stat(p)
		if err != nil {
			return fmt.Sprintf("executable %s: %v", path, err)
		}
		if info.Mode().Perm()&0022 != 0 && info.Mode()&os.ModeSticky == 0 {
			return fmt.Sprintf("executable %s: %s is writable by group or others", path, p)
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Uid != 0 && int(st.Uid) != os.Geteuid() {
			return fmt.Sprintf("executable %s: %s is owned by uid %d, not root or the current user", path, p, st.Uid)
		}
		if p == "/" || p == "." {
			return ""
		}
	}
}

var sizePattern = regexp.MustCompile(`^([1-9][0-9]{0,6})([MG])$`)

// parseSize converts "512M" or "2G" to bytes. Empty and "0" mean 0 (off).
func parseSize(s string) (uint64, error) {
	if s == "" || s == "0" {
		return 0, nil
	}
	m := sizePattern.FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("invalid size %q: use for example 512M or 2G", s)
	}
	n, _ := strconv.ParseUint(m[1], 10, 64)
	if m[2] == "G" {
		return n << 30, nil
	}
	return n << 20, nil
}

// minFree returns the free-memory floor in bytes for the app (0 = none).
func (c *Config) minFree(app *App) uint64 {
	if app.MinFreeBytes != nil {
		return *app.MinFreeBytes
	}
	return c.MinFreeBytes
}

// Only the public fields of App and Param are shown in discovery responses.
type App struct {
	Description string            `yaml:"description" json:"description"`
	Exec        string            `yaml:"exec" json:"-"`
	Args        []string          `yaml:"args" json:"-"`
	AppDir      string            `yaml:"-" json:"-"` // absolute bundle folder; empty for a flat app
	Env         map[string]string `yaml:"env" json:"-"`
	// Profiles name files in profiles.d (none by default: the gateway adds no profile of its own). Their lines,
	// then Properties, go to systemd-run verbatim as --property=LINE.
	Profiles   []string `yaml:"profiles" json:"-"`
	Properties []string `yaml:"properties" json:"-"`
	// MinFreeMemory overrides the global floor for this app ("0" = none).
	MinFreeMemory string           `yaml:"min_free_memory" json:"-"`
	MinFreeBytes  *uint64          `yaml:"-" json:"-"`
	Singleton     bool             `yaml:"singleton" json:"singleton"`
	Params        map[string]Param `yaml:"params" json:"params,omitempty"`
	// Test is an optional self-check for "ai-command-gateway test".
	Test *Test `yaml:"test" json:"-"`

	properties []string // resolved from Profiles and Properties at load
	removed    []string // lines taken out by "-" lines, with their origin
	paramOrder []string // Preserve the administrator's flag order, never the caller's.
}

// mountBundleExec appends the read-only and exec mount of a bundle's program
// to the resolved properties when exec lies inside the bundle folder. The file
// must be a regular file (no symlink) that only the current user can change.
func mountBundleExec(a *App) error {
	if a.AppDir == "" {
		return nil
	}
	exec := filepath.Clean(a.Exec)
	if !strings.HasPrefix(exec, a.AppDir+"/") {
		return nil
	}
	if strings.ContainsFunc(exec, func(r rune) bool { return r == ':' || unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return fmt.Errorf("exec %q must not contain ':', whitespace or control characters", exec)
	}
	// Every folder from the bundle down to the exec's folder must be a real,
	// trusted directory: a symlink or a group/world-writable one could be
	// swapped for something else.
	for d := filepath.Dir(exec); ; d = filepath.Dir(d) {
		li, err := os.Lstat(d)
		if err != nil {
			return err
		}
		if !li.IsDir() {
			return fmt.Errorf("%s must be a directory, not a symlink", d)
		}
		if err := checkTrustedPath(d, true); err != nil {
			return err
		}
		if d == a.AppDir {
			break
		}
	}
	info, err := os.Lstat(exec)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("exec %s must be a regular file, not a symlink", exec)
	}
	if err := checkTrusted(exec, info); err != nil {
		return err
	}
	a.properties = append(a.properties, "BindReadOnlyPaths="+exec, "ExecPaths="+exec)
	return nil
}

// SystemdProperties returns the resolved lines for systemd-run, in order.
func (a *App) SystemdProperties() []string { return a.properties }

// expand substitutes the documented variables in administrator-written
// configuration values: a leading "~" and ${HOME}, ${XDG_RUNTIME_DIR},
// ${XDG_STATE_HOME}, ${XDG_CONFIG_HOME}, ${UID}, ${CONFIG_DIR} (dir, the
// absolute configuration directory) and ${APP_DIR} (appDir, the bundle folder;
// an error when empty). A "$" that does not start "${" is
// literal; an unknown ${NAME} is an error. Never apply this to client
// parameters.
func expand(s, dir, appDir string) (string, error) {
	if s == "~" || strings.HasPrefix(s, "~/") {
		home, err := variable("HOME", dir, appDir)
		if err != nil {
			return "", err
		}
		s = home + s[1:]
	}
	var out strings.Builder
	for {
		i := strings.Index(s, "${")
		if i < 0 {
			out.WriteString(s)
			return out.String(), nil
		}
		end := strings.IndexByte(s[i:], '}')
		if end < 0 {
			return "", fmt.Errorf("unterminated variable in %q", s)
		}
		value, err := variable(s[i+2:i+end], dir, appDir)
		if err != nil {
			return "", err
		}
		out.WriteString(s[:i])
		out.WriteString(value)
		s = s[i+end+1:]
	}
}

func variable(name, dir, appDir string) (string, error) {
	home := os.Getenv("HOME")
	switch name {
	case "CONFIG_DIR":
		if !filepath.IsAbs(dir) {
			return "", fmt.Errorf("${CONFIG_DIR} is not known here")
		}
		return dir, nil
	case "APP_DIR":
		if appDir == "" {
			return "", fmt.Errorf("${APP_DIR} is only known in a bundle")
		}
		return appDir, nil
	case "UID":
		return strconv.Itoa(os.Getuid()), nil
	case "HOME":
		if !filepath.IsAbs(home) {
			return "", fmt.Errorf("${HOME} is not set to an absolute path")
		}
		return home, nil
	case "XDG_RUNTIME_DIR":
		return xdgDir(name, "/run/user/"+strconv.Itoa(os.Getuid()), "")
	case "XDG_STATE_HOME":
		return xdgDir(name, home, ".local/state")
	case "XDG_CONFIG_HOME":
		return xdgDir(name, home, ".config")
	}
	return "", fmt.Errorf("unknown variable ${%s}", name)
}

// xdgDir returns the environment value if it is absolute (as the XDG
// specification requires), otherwise fallback/sub.
func xdgDir(name, fallback, sub string) (string, error) {
	if v := os.Getenv(name); filepath.IsAbs(v) {
		return v, nil
	}
	if !filepath.IsAbs(fallback) {
		return "", fmt.Errorf("${%s} is unset and ${HOME} is not absolute", name)
	}
	return filepath.Join(fallback, sub), nil
}

// DefaultDir is the configuration directory used when nothing else is selected.
func DefaultDir() (string, error) {
	dir, err := xdgDir("XDG_CONFIG_HOME", os.Getenv("HOME"), ".config")
	return filepath.Join(dir, "ai-command-gateway"), err
}

// expandApp applies expand to the path-like administrator fields of an app.
func expandApp(a *App, dir string) (err error) {
	do := func(s *string) {
		if err == nil {
			*s, err = expand(*s, dir, a.AppDir)
		}
	}
	do(&a.Exec)
	for i, arg := range a.Args {
		if err == nil && strings.Contains(arg, "${APP_DIR}") {
			var v string
			if v, err = variable("APP_DIR", dir, a.AppDir); err == nil {
				a.Args[i] = strings.ReplaceAll(arg, "${APP_DIR}", v)
			}
		}
	}
	for k, v := range a.Env {
		do(&v)
		a.Env[k] = v
	}
	return err
}

// profileLines turns profile text into the lines handed to systemd-run as
// --property=LINE. The gateway does not interpret them: blank lines, comment
// lines (# or ;) and section headers ([Service]) are dropped, ${VARIABLES}
// are substituted (see expand), everything else is passed through as written.
func profileLines(text, dir, appDir string) ([]string, error) {
	var out []string
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' || line[0] == ';' || line[0] == '[' {
			continue
		}
		line, err := expand(line, dir, appDir)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", i+1, err)
		}
		if !validText(line) {
			return nil, fmt.Errorf("line %d: invalid text", i+1)
		}
		out = append(out, line)
	}
	return out, nil
}

// resolveProperties concatenates the named profiles in order, then the app's
// inline properties. A line starting with "-" is not passed on: it removes
// every identical earlier line (compared as text, after substitution), and
// must match at least one. Removals are recorded for check.
func resolveProperties(a *App, profiles map[string][]string, dir string) ([]string, error) {
	type line struct{ text, origin string }
	var props []line
	add := func(origin string, lines []string) error {
		for _, l := range lines {
			target, remove := strings.CutPrefix(l, "-")
			if !remove {
				props = append(props, line{l, origin})
				continue
			}
			kept := props[:0]
			for _, p := range props {
				if p.text == target {
					a.removed = append(a.removed, fmt.Sprintf("%q (%s)", target, p.origin))
				} else {
					kept = append(kept, p)
				}
			}
			if len(kept) == len(props) {
				return fmt.Errorf("%s: %q removes nothing: no identical earlier line", origin, l)
			}
			props = kept
		}
		return nil
	}
	for _, name := range a.Profiles {
		lines, ok := profiles[name]
		if !ok {
			return nil, fmt.Errorf("unknown profile %q", name)
		}
		if err := add("profile "+name, lines); err != nil {
			return nil, err
		}
	}
	inline, err := profileLines(strings.Join(a.Properties, "\n"), dir, a.AppDir)
	if err != nil {
		return nil, fmt.Errorf("properties: %w", err)
	}
	if err := add("properties", inline); err != nil {
		return nil, err
	}
	out := make([]string, len(props))
	for i, p := range props {
		out[i] = p.text
	}
	return out, nil
}

// Test describes a self-check of an app, run by "ai-command-gateway test" through the
// real systemd path.
type Test struct {
	// Params are run parameters, validated like a client's request.
	Params map[string]any `yaml:"params" json:"-"`
	// ExpectExit is the required exit code (default 0).
	ExpectExit *int `yaml:"expect_exit" json:"-"`
	// ExpectOutput is a regular expression the job's output must match.
	ExpectOutput string `yaml:"expect_output" json:"-"`
	// Timeout bounds the check (default 30s, at most 5m).
	Timeout Duration `yaml:"timeout" json:"-"`
	// Running is for servers: the check passes if the job is still active
	// after Timeout; it is stopped afterwards. Exclusive with ExpectExit.
	Running bool `yaml:"running" json:"-"`

	re *regexp.Regexp
}

// Test limits and default.
const (
	defaultTestTimeout = Duration(30 * time.Second)
	maxTestTimeout     = Duration(5 * time.Minute)
)

// expectedExit returns the exit code a finished job must have.
func (t *Test) expectedExit() int {
	if t.ExpectExit == nil {
		return 0
	}
	return *t.ExpectExit
}

// outputMatches reports whether text satisfies expect_output (true if unset).
func (t *Test) outputMatches(text string) bool { return t.re == nil || t.re.MatchString(text) }

// Invocation builds the command line of the check from its parameters.
func (t *Test) Invocation(a *App) (Invocation, error) {
	body, err := json.Marshal(t.Params)
	if err != nil {
		return Invocation{}, err
	}
	if t.Params == nil {
		body = []byte("{}")
	}
	params, err := ParseParams(body)
	if err != nil {
		return Invocation{}, err
	}
	return BuildInvocation(a, params)
}

func validateTest(a *App) error {
	t := a.Test
	if t == nil {
		return nil
	}
	if t.Timeout == 0 {
		t.Timeout = defaultTestTimeout
	}
	if t.Timeout < Duration(time.Second) || t.Timeout > maxTestTimeout {
		return errors.New("test: timeout must be 1s..5m")
	}
	if t.Running && t.ExpectExit != nil {
		return errors.New("test: running and expect_exit exclude each other")
	}
	if t.ExpectOutput != "" {
		re, err := regexp.Compile(t.ExpectOutput)
		if err != nil {
			return fmt.Errorf("test: expect_output: %w", err)
		}
		t.re = re
	}
	if _, err := t.Invocation(a); err != nil {
		return fmt.Errorf("test: params: %w", err)
	}
	return nil
}

// Invocation is a fully validated command line, ready to be launched.
type Invocation struct {
	Argv []string          `json:"argv"`
	Env  map[string]string `json:"env,omitempty"`
}

// validText reports whether s is valid UTF-8 without NUL bytes.
func validText(s string) bool { return utf8.ValidString(s) && !strings.ContainsRune(s, 0) }

// Caller optionally identifies who asked for a job. It is informational only
// (never used for access control) and is stored with the job.
type Caller struct {
	Starter     string `json:"starter,omitempty"`     // program or agent that asked, at most 64 bytes
	PID         int    `json:"pid,omitempty"`         // its process ID
	Description string `json:"description,omitempty"` // why, at most 200 bytes
}

const (
	maxStarter     = 64
	maxDescription = 200
	maxPID         = 1 << 22 // Linux pid_max upper bound
)

func printable(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.In(r, unicode.Bidi_Control) {
			return false
		}
	}
	return true
}

// Validate checks each supplied field. With require set, starter and
// description must be present (pid stays optional, not every caller has one).
func (c *Caller) Validate(require bool) error {
	if c == nil {
		if require {
			return errors.New("this client must identify the caller: send caller {starter, description}")
		}
		return nil
	}
	if len(c.Starter) > maxStarter || len(c.Description) > maxDescription || !printable(c.Starter) || !printable(c.Description) {
		return fmt.Errorf("invalid caller: starter up to %d and description up to %d printable bytes", maxStarter, maxDescription)
	}
	if c.PID < 0 || c.PID > maxPID {
		return errors.New("invalid caller pid")
	}
	if require && (c.Starter == "" || c.Description == "") {
		return errors.New("caller needs starter and description")
	}
	return nil
}
