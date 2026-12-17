package gw

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const exampleApp = `description: Print a short validated label
exec: /usr/bin/printf
args: ['%s\n']
profiles: [strict]
params:
  label: {positional: true, type: regexp, pattern: '[a-zA-Z0-9_]{1,32}', required: true}
`

type requestFunc func(string, string, string, string, int) string

func testHTTP(t *testing.T, runner *testRunner) (requestFunc, *Jobs) {
	t.Helper()
	base := installation(t)
	put(t, base, "tokens/second", strings.Repeat("a", 64))
	put(t, base, "apps.d/example.yml", exampleApp)
	put(t, base, "apps.d/off.disabled.yml", "{")
	put(t, base, "config.yml", strings.Replace(starter(t, "config.yml"), "apps: [system-info]", "apps: [system-info, off]", 1)+"  second: {apps: [example]}\n")
	cfg, err := LoadConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	store := mustOpenJobs(t, runner, 1, 10)
	server := httptest.NewUnstartedServer(nil)
	cfg.Listen = server.Listener.Addr().String()
	server.Config.Handler = NewHandler(cfg, store, runner)
	server.Start()
	t.Cleanup(server.Close)
	client := server.Client()
	client.Timeout = 5 * time.Second
	auth := map[string]string{"local": strings.TrimSpace(readFile(t, filepath.Join(base, "tokens/local"))), "other": strings.Repeat("a", 64)}
	return func(who, method, path, body string, want int) string {
		t.Helper()
		req, err := http.NewRequest(method, server.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if who != "" {
			req.Header.Set("Authorization", "Bearer "+auth[who])
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != want || strings.Contains(string(out), "private detail") {
			t.Fatalf("%s %s: %d want %d: %.200s", method, path, resp.StatusCode, want, out)
		}
		return string(out)
	}, store
}

func TestHTTPDiscoveryAndPermissions(t *testing.T) {
	r := &testRunner{}
	req, _ := testHTTP(t, r)
	for _, path := range []string{"/apps", "/apps/system-info", "/jobs", "/jobs/123/logs"} {
		req("", "GET", path, "", 401)
	}
	req("bad", "POST", "/apps/system-info/run", "{}", 401)
	out := req("other", "GET", "/apps", "", 200)
	if !strings.Contains(out, "regexp") || !strings.Contains(out, "label") || strings.Contains(out, "system-info") || strings.Contains(out, "/usr/bin") {
		t.Fatal(out)
	}
	// The Markdown catalog is gone: skills are files written by serve.
	req("local", "GET", "/skill", "", 404)
	req("local", "GET", "/apps/system-info", "", 200)
	req("other", "GET", "/apps/system-info", "", 404)
	req("other", "POST", "/apps/system-info/run", "{}", 404)
	req("local", "POST", "/apps/example/run", "{}", 404)
	for _, data := range []string{`{"params":{"label":"$x"}}`, `[]`, `{}`, `{"label":"ok"}`, `{"params":{"label":"ok","exec":"/bin/sh"}}`} {
		req("other", "POST", "/apps/example/run", data, 400)
	}
	req("other", "POST", "/apps/example/run", strings.Repeat("x", maxBody+1), 413)
	for _, wait := range []string{"-1s", "1m", "error"} {
		req("local", "POST", "/apps/system-info/run?wait="+wait, "{}", 400)
	}
	if r.Starts.Load() != 0 {
		t.Fatal("unauthorized or invalid launch reached runner")
	}
	out = req("other", "POST", "/apps/example/run?wait=0s", `{"params":{"label":"ok"}}`, 202)
	var j Job
	if json.Unmarshal([]byte(out), &j) != nil || !jobIDPattern.MatchString(j.ID) {
		t.Fatal(out)
	}
	path := "/jobs/" + j.ID
	req("other", "POST", "/apps/example/run?wait=0s", `{"params":{"label":"ok"}}`, 409)
	if !strings.Contains(req("other", "GET", "/jobs", "", 200), j.ID) || strings.Contains(req("local", "GET", "/jobs", "", 200), j.ID) {
		t.Fatal("job isolation")
	}
	req("local", "GET", path, "", 404)
	req("local", "GET", path+"/logs", "", 404)
	req("local", "POST", path+"/stop", "", 404)
	req("local", "POST", path+"/restart", "", 404)
	if r.LogCalls.Load() != 0 || r.Stops.Load() != 0 {
		t.Fatal("cross-owner operation reached runner")
	}
	req("other", "GET", path, "", 200)
	req("other", "GET", path+"/logs?tail=501", "", 400)
	req("other", "GET", path+"/logs?tail=5", "", 200)
	r.Broken.Store(true)
	req("other", "GET", path+"/logs", "", 503)
	if !strings.Contains(req("other", "POST", path+"/stop", "", 202), `"stopping"`) {
		t.Fatal("stop")
	}
	req("other", "POST", path+"/stop?wait=31s", "", 400)
}

func TestHTTPInline(t *testing.T) {
	r := &testRunner{State: "finished", Code: new(0)}
	req, store := testHTTP(t, r)
	done := make(chan struct{})
	defer close(done)
	go func() {
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				store.Refresh()
			}
		}
	}()
	out := req("local", "POST", "/apps/system-info/run", "{}", 200)
	for _, s := range []string{`"finished"`, `"exit_code":0`, `job output`} {
		if !strings.Contains(out, s) {
			t.Fatal(out)
		}
	}
	r.Broken.Store(true)
	req("local", "POST", "/apps/system-info/run", "{}", 200)
}

func TestHTTPRestartRequiresGrantAndStop(t *testing.T) {
	r := &testRunner{State: "running", StopErr: errors.New("private detail")}
	req, store := testHTTP(t, r)
	// Simulate a still-live service whose grant was removed from the catalog.
	job, err := store.Run("local", "example", &App{}, Invocation{}, RunRequest{})
	if err != nil {
		t.Fatal(err)
	}
	req("local", "POST", "/jobs/"+job.ID+"/restart", "", 404)
	if r.Stops.Load() != 0 {
		t.Fatal("revoked grant stopped service")
	}

	r = &testRunner{State: "running", StopErr: errors.New("private detail")}
	req, store = testHTTP(t, r)
	job, err = store.Run("local", "system-info", &App{}, Invocation{}, RunRequest{})
	if err != nil {
		t.Fatal(err)
	}
	req("local", "POST", "/jobs/"+job.ID+"/restart", "", 503)
	if got, _ := store.Get("local", job.ID); got.Status != "running" || r.Stops.Load() != 1 || r.Starts.Load() != 1 {
		t.Fatal("failed stop must not launch a replacement")
	}
}

func TestHTTPFailures(t *testing.T) {
	r := &testRunner{State: "lost", StartErr: errors.New("private detail")}
	req, _ := testHTTP(t, r)
	req("local", "POST", "/apps/system-info/run", "{}", 503)
	r = &testRunner{StopErr: errors.New("private detail")}
	req, _ = testHTTP(t, r)
	out := req("local", "POST", "/apps/system-info/run?wait=1ms", "{}", 202)
	var j Job
	if err := json.Unmarshal([]byte(out), &j); err != nil {
		t.Fatal(err)
	}
	req("local", "POST", "/jobs/"+j.ID+"/stop", "", 503)
}

func TestLaunchFailureLogged(t *testing.T) {
	base := installation(t)
	cfg, err := LoadConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Listen = "127.0.0.1:8765"
	r := &testRunner{State: "lost", StartErr: errors.New("unit start failed")}
	var out strings.Builder
	h := NewLoggingHandler(cfg, mustOpenJobs(t, r, 5, 10), r, &out)
	token := strings.TrimSpace(readFile(t, filepath.Join(base, "tokens/local")))
	req := httptest.NewRequest("POST", "/apps/system-info/run", strings.NewReader("{}"))
	req.Host = cfg.Listen
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 503 || strings.Contains(rec.Body.String(), "unit start failed") {
		t.Errorf("response changed: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(out.String(), `error="unit start failed"`) {
		t.Errorf("log lacks the error:\n%s", out.String())
	}
}

func TestHTTPRestartRecoveryAndConcurrency(t *testing.T) {
	base := installation(t)
	cfg, err := LoadConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	r := &testRunner{State: "running"}
	app := cfg.Apps["system-info"]
	app.Singleton = true
	s := mustOpenJobs(t, r, 4, 10)
	// Parameters too large to keep with the unit make a restart impossible after a gateway restart.
	huge := map[string]json.RawMessage{"x": json.RawMessage(`"` + strings.Repeat("a", 9000) + `"`)}
	first, err := s.Run("local", "system-info", app, Invocation{Argv: []string{"/example", "sensitive-argument"}}, RunRequest{Params: huge})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(r.units[0].Label, "sensitive-argument") {
		t.Fatal("argument stored with the unit")
	}
	recovered := mustOpenJobs(t, r, 4, 10)
	if _, err := recovered.Restart("local", first.ID, app); !errors.Is(err, ErrNoReplay) || r.Stops.Load() != 0 {
		t.Fatalf("recovered job stopped: %v", err)
	}
	if _, err := s.Restart("other", first.ID, app); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			job, err := s.Restart("local", first.ID, app)
			if err != nil || job.Status != "restarting" {
				t.Error(job, err)
			}
		})
	}
	group.Wait()
	if r.Stops.Load() != 1 || r.Starts.Load() != 1 {
		t.Fatalf("restart must stop once and not start before the unit is gone: stops=%d starts=%d", r.Stops.Load(), r.Starts.Load())
	}
}

func TestHTTPHostHeader(t *testing.T) {
	base := installation(t)
	cfg, err := LoadConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Listen = "127.0.0.1:8765"
	h := NewHandler(cfg, nil, &testRunner{})
	token := strings.TrimSpace(readFile(t, filepath.Join(base, "tokens/local")))
	for host, want := range map[string]int{
		"127.0.0.1:8765": 200, "localhost:8765": 200, "LocalHost:8765": 200, "[::1]:8765": 200,
		"127.0.0.1:9": 403, "127.0.0.1": 403, "evil.example:8765": 403, "evil.example": 403, "10.0.0.1:8765": 403, "": 403,
	} {
		r := httptest.NewRequest("GET", "/apps", nil)
		r.Host = host
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("Host %q: %d want %d", host, w.Code, want)
		}
	}
}

func TestHTTPFailedAuthLimit(t *testing.T) {
	req, _ := testHTTP(t, &testRunner{})
	for range maxAuthFailures {
		req("", "GET", "/apps", "", 401)
	}
	// The failure budget is spent: unauthenticated requests are throttled,
	// but valid clients keep working.
	req("", "GET", "/apps", "", 429)
	req("local", "GET", "/apps", "", 200)
	req("other", "GET", "/apps", "", 200)
}

func TestHTTPMinFreeMemory(t *testing.T) {
	base := installation(t)
	put(t, base, "config.yml", "min_free_memory: 1G\n"+starter(t, "config.yml"))
	put(t, base, "apps.d/lax.yml", "description: lax\nexec: /usr/bin/uname\nprofiles: [strict]\nmin_free_memory: \"0\"\n")
	put(t, base, "apps.d/strict.yml", "description: strict\nexec: /usr/bin/uname\nprofiles: [strict]\nmin_free_memory: 4G\n")
	cfg, err := LoadConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Clients["local"] = Client{Apps: []string{"system-info", "lax", "strict"}}
	cfg.Listen = "127.0.0.1:8765"
	r := &testRunner{State: "running"}
	h := NewHandler(cfg, mustOpenJobs(t, r, 5, 10), r)
	token := strings.TrimSpace(readFile(t, filepath.Join(base, "tokens/local")))
	old := memAvailable
	t.Cleanup(func() { memAvailable = old })
	var free uint64 = 2 << 30
	var failure error
	memAvailable = func() (uint64, error) { return free, failure }
	post := func(app string) int {
		req := httptest.NewRequest("POST", "/apps/"+app+"/run?wait=0s", strings.NewReader("{}"))
		req.Host = cfg.Listen
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w.Code
	}
	for _, c := range []struct {
		app  string
		free uint64
		want int
	}{{"system-info", 2 << 30, 202}, {"system-info", 1<<30 - 1, 503}, {"system-info", 1 << 30, 202}, {"lax", 0, 202}, {"strict", 3 << 30, 503}, {"strict", 4 << 30, 202}} {
		free = c.free
		if got := post(c.app); got != c.want {
			t.Errorf("%s with %d free: %d want %d", c.app, c.free, got, c.want)
		}
	}
	failure = errors.New("no meminfo")
	if got := post("system-info"); got != 503 {
		t.Errorf("unreadable meminfo: %d", got)
	}
	failure = nil
	r.Starts.Store(0)
	free = 1 << 20
	post("system-info")
	if r.Starts.Load() != 0 {
		t.Error("job started despite low memory")
	}
}

func TestParseMemAvailable(t *testing.T) {
	got, err := parseMemAvailable(bufio.NewScanner(strings.NewReader("MemTotal: 10 kB\nMemAvailable:    2048 kB\n")))
	if err != nil || got != 2<<20 {
		t.Fatal(got, err)
	}
	if _, err := parseMemAvailable(bufio.NewScanner(strings.NewReader("MemTotal: 10 kB\n"))); err == nil {
		t.Fatal("missing field accepted")
	}
}

type memoryRunner struct {
	testRunner
	asked [][]string
}

func (m *memoryRunner) Memory(_ context.Context, ids []string) (map[string]uint64, error) {
	m.asked = append(m.asked, ids)
	result := map[string]uint64{}
	for _, id := range ids {
		result[id] = 4096
	}
	return result, nil
}

func TestHTTPJobMemory(t *testing.T) {
	m := &memoryRunner{}
	m.State = "running"
	base := installation(t)
	cfg, err := LoadConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Listen = "127.0.0.1:8765"
	store := mustOpenJobs(t, m, 5, 10)
	h := NewHandler(cfg, store, m)
	token := strings.TrimSpace(readFile(t, filepath.Join(base, "tokens/local")))
	get := func(method, path string) string {
		r := httptest.NewRequest(method, path, strings.NewReader("{}"))
		r.Host = cfg.Listen
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Body.String()
	}
	var job Job
	if err := json.Unmarshal([]byte(get("POST", "/apps/system-info/run?wait=0s")), &job); err != nil {
		t.Fatal(err)
	}
	if job.MemoryBytes != nil {
		t.Error("run response must not query memory")
	}
	for _, path := range []string{"/jobs", "/jobs/" + job.ID} {
		if out := get("GET", path); !strings.Contains(out, `"memory_bytes":4096`) {
			t.Errorf("%s: %s", path, out)
		}
	}
	m.State = "finished"
	zero := 0
	m.Code = &zero
	store.Refresh()
	m.asked = nil
	if out := get("GET", "/jobs"); strings.Contains(out, "memory_bytes") || len(m.asked) != 0 {
		t.Errorf("finished job queried or reported memory: %s %v", out, m.asked)
	}
}

func TestHTTPCaller(t *testing.T) {
	base := installation(t)
	put(t, base, "tokens/strict", strings.Repeat("b", 64))
	put(t, base, "config.yml", starter(t, "config.yml")+"  strict: {apps: [system-info], require_caller: true}\n")
	cfg, err := LoadConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Listen = "127.0.0.1:8765"
	r := &testRunner{State: "running"}
	store := mustOpenJobs(t, r, 9, 20)
	h := NewHandler(cfg, store, r)
	post := func(token, body string) (int, string) {
		req := httptest.NewRequest("POST", "/apps/system-info/run?wait=0s", strings.NewReader(body))
		req.Host = cfg.Listen
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}
	local := strings.TrimSpace(readFile(t, filepath.Join(base, "tokens/local")))
	strict := strings.Repeat("b", 64)
	for _, tt := range []struct {
		token, body string
		want        int
	}{
		{local, `{}`, 202},
		{local, `{"caller":{"starter":"agent","pid":7,"description":"why"}}`, 202},
		{local, `{"caller":{"starter":"agent"}}`, 202},
		{local, `{"caller":{"bogus":1}}`, 400},
		{local, `{"caller":"agent"}`, 400},
		{local, `{"caller":{"starter":"a\nb"}}`, 400},
		{local, `{"caller":{"starter":"` + strings.Repeat("x", 65) + `"}}`, 400},
		{local, `{"caller":{"pid":-1}}`, 400},
		{local, `{"unknown":1}`, 400},
		{strict, `{}`, 400},
		{strict, `{"caller":{"starter":"agent"}}`, 400},
		{strict, `{"caller":{"starter":"agent","description":"why"}}`, 202},
	} {
		if code, body := post(tt.token, tt.body); code != tt.want {
			t.Errorf("%s: %d want %d: %s", tt.body, code, tt.want, body)
		}
	}
	// The caller survives a restart of the gateway (stored with the unit).
	store = mustOpenJobs(t, r, 9, 20)
	list := store.List("strict")
	if len(list) != 1 || list[0].Caller == nil || list[0].Caller.Description != "why" {
		t.Fatalf("stored caller: %+v", list)
	}
}

func TestHTTPStopIsAsynchronous(t *testing.T) {
	r := &testRunner{State: "running"}
	req, store := testHTTP(t, r)
	var j Job
	if err := json.Unmarshal([]byte(req("local", "POST", "/apps/system-info/run?wait=0s", "{}", 202)), &j); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(req("local", "POST", "/jobs/"+j.ID+"/stop?wait=50ms", "", 202), `"stopping"`) {
		t.Fatal("stop must report stopping while the unit is alive")
	}
	r.Set("lost", nil)
	store.Refresh()
	if !strings.Contains(req("local", "GET", "/jobs/"+j.ID, "", 200), `"stopped"`) {
		t.Fatal("refresh must record stopped")
	}
	// A stop on a finished job is a no-op that reports the final status.
	if !strings.Contains(req("local", "POST", "/jobs/"+j.ID+"/stop?wait=5s", "", 200), `"stopped"`) || r.Stops.Load() != 1 {
		t.Fatal("repeated stop")
	}
	// ?wait returns as soon as the job is terminal.
	r.Set("running", nil)
	if err := json.Unmarshal([]byte(req("local", "POST", "/apps/system-info/run?wait=0s", "{}", 202)), &j); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(100 * time.Millisecond)
		r.Set("lost", nil)
		store.Refresh()
	}()
	start := time.Now()
	if !strings.Contains(req("local", "POST", "/jobs/"+j.ID+"/stop?wait=20s", "", 200), `"stopped"`) || time.Since(start) > 10*time.Second {
		t.Fatal("wait did not return early")
	}
}

func TestHTTPDisabledApp(t *testing.T) {
	req, _ := testHTTP(t, &testRunner{})
	for _, call := range [][2]string{{"GET", "/apps/off"}, {"POST", "/apps/off/run"}} {
		if out := req("local", call[0], call[1], "{}", 404); !strings.Contains(out, "app disabled") {
			t.Errorf("%s %s: %s", call[0], call[1], out)
		}
		if out := req("other", call[0], call[1], "{}", 404); !strings.Contains(out, "app not found") {
			t.Errorf("ungranted %s %s: %s", call[0], call[1], out)
		}
	}
	if out := req("local", "GET", "/apps/nope", "", 404); !strings.Contains(out, "app not found") {
		t.Error(out)
	}
	if out := req("local", "GET", "/apps", "", 200); strings.Contains(out, `"off"`) {
		t.Error(out)
	}
}

func TestRequestLog(t *testing.T) {
	base := installation(t)
	put(t, base, "apps.d/secret.yml", "description: s\nexec: /usr/bin/true\nprofiles: [strict]\nparams:\n  key: {type: string, env: KEY}\n  label: {type: string, flag: --label}\n")
	cfg, err := LoadConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Clients["local"] = Client{Apps: []string{"secret"}}
	cfg.Listen = "127.0.0.1:8765"
	r := &testRunner{State: "running"}
	var out strings.Builder
	h := NewLoggingHandler(cfg, mustOpenJobs(t, r, 5, 10), r, &out)
	token := strings.TrimSpace(readFile(t, filepath.Join(base, "tokens/local")))
	do := func(auth, method, path, body string) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Host = cfg.Listen
		if auth != "" {
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		h.ServeHTTP(httptest.NewRecorder(), req)
	}
	do(token, "POST", "/apps/secret/run?wait=0s", `{"params":{"key":"hunter2","label":"x"},"caller":{"starter":"agent"}}`)
	do("", "GET", "/jobs", "")
	log := out.String()
	for _, want := range []string{`client=local op="POST /apps/secret/run?wait=0s" status=202 app=secret`, `"key":"<redacted>"`, `"label":"x"`, `caller={"starter":"agent"}`, "job=", `client=- op="GET /jobs" status=401`} {
		if !strings.Contains(log, want) {
			t.Errorf("log lacks %q:\n%s", want, log)
		}
	}
	if strings.Contains(log, "hunter2") {
		t.Errorf("log leaks an env parameter:\n%s", log)
	}
}
