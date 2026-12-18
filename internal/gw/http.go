package gw

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type api struct {
	cfg    *Config
	jobs   *Jobs
	runner Runner
	log    *log.Logger
}

// NewHandler returns the HTTP handler serving the gateway API, without request logging.
func NewHandler(cfg *Config, store *Jobs, r Runner) http.Handler {
	return NewLoggingHandler(cfg, store, r, io.Discard)
}

// NewLoggingHandler is NewHandler that writes one line per request to out:
// client name, operation, status and details (parameters routed to the
// environment with env: are redacted).
func NewLoggingHandler(cfg *Config, store *Jobs, r Runner, out io.Writer) http.Handler {
	return api{cfg, store, r, log.New(out, "", log.LstdFlags)}.handler()
}

// recorder captures the status and the details a handler adds for the log.
type recorder struct {
	http.ResponseWriter
	status  int
	details []string
}

func (r *recorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// note adds a detail to the request's log line.
func note(w http.ResponseWriter, format string, args ...any) {
	if r, ok := w.(*recorder); ok {
		r.details = append(r.details, fmt.Sprintf(format, args...))
	}
}

// NewServer returns the HTTP server for the API with conservative timeouts.
func NewServer(h http.Handler) *http.Server {
	return &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: requestTimeout, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10}
}

func respond(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
func problem(w http.ResponseWriter, status int, msg string) {
	respond(w, status, map[string]string{"error": msg})
}

func (a api) handler() http.Handler {
	mux := http.NewServeMux()
	limits, stopLimits := clientLimits(a.cfg.Clients), clientLimits(a.cfg.Clients)
	failures := &rateWindow{times: make([]time.Time, maxAuthFailures)}
	route := func(pattern string, h func(http.ResponseWriter, *http.Request, string)) {
		mux.HandleFunc(pattern, func(rw http.ResponseWriter, r *http.Request) {
			rec := &recorder{ResponseWriter: rw, status: 200}
			w := http.ResponseWriter(rec)
			owner := ""
			defer func() {
				name := owner
				if name == "" {
					name = "-"
				}
				line := fmt.Sprintf("client=%s op=%q status=%d", name, r.Method+" "+r.URL.RequestURI(), rec.status)
				if len(rec.details) > 0 {
					line += " " + strings.Join(rec.details, " ")
				}
				a.log.Print(line)
			}()
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			if ok && len(r.Header.Values("Authorization")) == 1 {
				owner = a.cfg.Owner(token)
			}
			if owner == "" {
				// Only unauthenticated requests are throttled; a valid token
				// is never blocked by the failure budget.
				now := time.Now()
				if failures.exhausted(now) {
					problem(w, 429, "too many failed authentication attempts")
					return
				}
				failures.record(now)
				w.Header().Set("WWW-Authenticate", "Bearer")
				problem(w, 401, "unauthorized")
				return
			}
			// Stopping has a budget of its own, so exhausting the general one
			// cannot prevent a client from stopping its jobs.
			limit := limits[owner]
			if pattern == "POST /jobs/{id}/stop" {
				limit = stopLimits[owner]
			}
			if !limit.allow(time.Now()) {
				problem(w, 429, "client request limit reached")
				return
			}
			h(w, r, owner)
		})
	}
	route("GET /apps", a.catalog)
	route("GET /apps/{name}", a.catalog)
	route("POST /apps/{name}/run", a.run)
	route("GET /jobs", a.job)
	route("GET /jobs/{id}", a.job)
	route("POST /jobs/{id}/stop", a.job)
	route("POST /jobs/{id}/restart", a.job)
	route("GET /jobs/{id}/logs", a.job)
	return a.localHost(http.NewCrossOriginProtection().Handler(mux))
}

// localHost refuses requests whose Host header is not localhost or a numeric
// IP address on the listen port. This defeats DNS rebinding, where a hostile
// web page resolves its own name to the gateway's address and talks to the
// gateway through the browser: such a request names the page's domain.
func (a api) localHost(next http.Handler) http.Handler {
	port := strconv.Itoa(a.cfg.Port)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, got, err := net.SplitHostPort(r.Host)
		_, ipErr := netip.ParseAddr(host)
		if err != nil || got != port || (ipErr != nil && !strings.EqualFold(host, "localhost")) {
			problem(w, 403, "invalid Host header")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// missing answers 404 for an app the client cannot use: "app disabled" when it
// is granted but switched off, otherwise "app not found".
func (a api) missing(w http.ResponseWriter, owner, name string) {
	if slices.Contains(a.cfg.Disabled, name) && slices.Contains(a.cfg.Clients[owner].Apps, name) {
		problem(w, 404, "app disabled")
		return
	}
	problem(w, 404, "app not found")
}

func (a api) app(owner, name string) *App {
	if !slices.Contains(a.cfg.Clients[owner].Apps, name) {
		return nil
	}
	return a.cfg.Apps[name]
}
func (a api) catalog(w http.ResponseWriter, r *http.Request, owner string) {
	if name := r.PathValue("name"); name != "" {
		app := a.app(owner, name)
		if app == nil {
			a.missing(w, owner, name)
			return
		}
		respond(w, 200, app)
		return
	}
	apps := a.cfg.ClientApps(owner)
	respond(w, 200, apps)
}

func (a api) run(w http.ResponseWriter, r *http.Request, owner string) {
	name := r.PathValue("name")
	app := a.app(owner, name)
	if app == nil {
		a.missing(w, owner, name)
		return
	}
	wait, ok := parseWait(w, r, time.Duration(a.cfg.DefaultWait))
	if !ok {
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		problem(w, 413, "invalid or oversized body")
		return
	}
	req, err := ParseRunRequest(raw)
	if err == nil {
		err = req.Caller.Validate(a.cfg.Clients[owner].RequireCaller)
	}
	if err != nil {
		problem(w, 400, err.Error())
		return
	}
	note(w, "app=%s params=%s", name, logParams(app, req.Params))
	if req.Caller != nil {
		c, _ := json.Marshal(req.Caller)
		note(w, "caller=%s", c)
	}
	inv, err := BuildInvocation(app, req.Params)
	if err != nil {
		note(w, "error=%q", err.Error())
		problem(w, 400, err.Error())
		return
	}
	if floor := a.cfg.minFree(app); floor > 0 {
		free, err := memAvailable()
		if err != nil {
			problem(w, 503, "free memory could not be determined")
			return
		}
		if free < floor {
			problem(w, 503, "not enough free memory on the host to start this app")
			return
		}
	}
	job, err := a.jobs.Run(owner, name, app, inv, req)
	if errors.Is(err, ErrBusy) {
		problem(w, 409, "capacity or singleton limit reached")
		return
	}
	if err != nil {
		note(w, "error=%q", err.Error())
		respond(w, 503, map[string]any{"error": "launch not confirmed; check job status and host diagnostics", "job": job})
		return
	}
	note(w, "job=%s", job.ID)
	if wait > 0 {
		job = a.wait(r.Context(), owner, job, wait)
	}
	note(w, "job_status=%s", job.Status)
	if Active(job.Status) {
		respond(w, 202, job)
		return
	}
	out, err := a.logs(r.Context(), job.ID, 100, "")
	if err != nil {
		respond(w, 200, job)
		return
	}
	respond(w, 200, struct {
		Job
		Output
	}{job, out})
}

// parseWait reads ?wait= (0s..30s), or returns def when it is absent. It
// answers 400 itself and reports false for a bad value.
func parseWait(w http.ResponseWriter, r *http.Request, def time.Duration) (time.Duration, bool) {
	q := r.URL.Query()
	if !q.Has("wait") {
		return def, true
	}
	wait, err := time.ParseDuration(q.Get("wait"))
	if err != nil || wait < 0 || wait > maxWait {
		problem(w, 400, "wait must be 0s..30s")
		return 0, false
	}
	return wait, true
}

func (a api) wait(ctx context.Context, owner string, j Job, d time.Duration) Job {
	deadline := time.NewTimer(d)
	defer deadline.Stop()
	tick := time.NewTicker(40 * time.Millisecond)
	defer tick.Stop()
	for Active(j.Status) {
		select {
		case <-ctx.Done():
			return j
		case <-deadline.C:
			return j
		case <-tick.C:
			next, err := a.jobs.Get(owner, j.ID)
			if err != nil {
				return j
			}
			j = next
		}
	}
	return j
}

// withMemory attaches the live memory of active jobs. A failure only omits the
// figure; it never turns a status request into an error.
func (a api) withMemory(ctx context.Context, list ...Job) []Job {
	reader, ok := a.runner.(MemoryReader)
	var ids []string
	for _, j := range list {
		if Active(j.Status) {
			ids = append(ids, j.ID)
		}
	}
	if !ok || len(ids) == 0 {
		return list
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	memory, err := reader.Memory(ctx, ids)
	if err != nil {
		return list
	}
	for i := range list {
		if n, ok := memory[list[i].ID]; ok {
			list[i].MemoryBytes = &n
		}
	}
	return list
}

func (a api) logs(ctx context.Context, id string, n int, after string) (Output, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	return a.runner.Logs(ctx, id, n, after)
}
func (a api) job(w http.ResponseWriter, r *http.Request, owner string) {
	id := r.PathValue("id")
	if id == "" {
		list := a.jobs.List(owner)
		respond(w, 200, a.withMemory(r.Context(), list...))
		return
	}
	j, err := a.jobs.Get(owner, id)
	if err != nil {
		problem(w, 404, "job not found")
		return
	}
	note(w, "app=%s job_status=%s", j.App, j.Status)
	if r.Pattern == "POST /jobs/{id}/restart" {
		app := a.app(owner, j.App)
		if app == nil {
			a.missing(w, owner, j.App)
			return
		}
		next, err := a.jobs.Restart(owner, id, app)
		switch {
		case errors.Is(err, ErrNoReplay):
			problem(w, 409, ErrNoReplay.Error())
		case err != nil:
			respond(w, 503, map[string]any{"error": "restart not requested; check the job before retrying", "job": next})
		default:
			respond(w, 202, next)
		}
		return
	}
	if r.Method == http.MethodPost {
		wait, ok := parseWait(w, r, 0)
		if !ok {
			return
		}
		j, err = a.jobs.Stop(owner, id)
		if err != nil {
			problem(w, 503, "stop not confirmed")
			return
		}
		if wait > 0 {
			j = a.wait(r.Context(), owner, j, wait)
		}
		if Active(j.Status) {
			respond(w, 202, j)
			return
		}
	} else if strings.HasSuffix(r.Pattern, "/logs") {
		n := 50
		if q := r.URL.Query(); q.Has("tail") {
			n, err = strconv.Atoi(q.Get("tail"))
			if err != nil || n < 1 || n > 500 {
				problem(w, 400, "tail must be 1..500")
				return
			}
		}
		after := r.URL.Query().Get("after")
		out, err := a.logs(r.Context(), j.ID, n, after)
		if errors.Is(err, errInvalidCursor) {
			problem(w, 400, "invalid cursor")
			return
		}
		if err != nil {
			problem(w, 503, "logs unavailable")
			return
		}
		respond(w, 200, out)
		return
	}
	respond(w, 200, a.withMemory(r.Context(), j)[0])
}

// The next slot holds the oldest accepted request, or zero during warm-up.
// Only configured clients allocate memory, never arbitrary bearer tokens.
type rateWindow struct {
	mu    sync.Mutex
	times []time.Time
	next  int
}

func clientLimits(clients map[string]Client) map[string]*rateWindow {
	limits := make(map[string]*rateWindow, len(clients))
	for name, client := range clients {
		n := 120
		if client.RequestsPerMinute != nil {
			n = *client.RequestsPerMinute
		}
		limits[name] = &rateWindow{times: make([]time.Time, n)}
	}
	return limits
}

func (q *rateWindow) allow(now time.Time) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if now.Sub(q.times[q.next]) < time.Minute {
		return false
	}
	q.times[q.next] = now
	q.next = (q.next + 1) % len(q.times)
	return true
}

// exhausted reports whether the window already holds n events within the last
// minute, without recording anything.
func (q *rateWindow) exhausted(now time.Time) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return now.Sub(q.times[q.next]) < time.Minute
}

// record adds an event unconditionally, evicting the oldest one.
func (q *rateWindow) record(now time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.times[q.next] = now
	q.next = (q.next + 1) % len(q.times)
}

// maxAuthFailures bounds failed credential checks per minute across all
// callers. Once reached, unauthenticated requests are refused with 429; valid tokens are unaffected.
const maxAuthFailures = 60

// memAvailable returns MemAvailable in bytes; tests replace it.
var memAvailable = func() (uint64, error) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, err
	}
	defer f.Close()
	return parseMemAvailable(bufio.NewScanner(f))
}

func parseMemAvailable(sc *bufio.Scanner) (uint64, error) {
	for sc.Scan() {
		value, ok := strings.CutPrefix(sc.Text(), "MemAvailable:")
		if !ok {
			continue
		}
		fields := strings.Fields(value)
		if len(fields) != 2 || fields[1] != "kB" {
			break
		}
		kb, err := strconv.ParseUint(fields[0], 10, 64)
		return kb << 10, err
	}
	return 0, errors.New("MemAvailable not found in /proc/meminfo")
}

// logParams renders run parameters for the log, hiding env: parameters.
func logParams(app *App, params map[string]json.RawMessage) string {
	shown := make(map[string]json.RawMessage, len(params))
	for k, v := range params {
		shown[k] = v
		if p, ok := app.Params[k]; ok && p.Env != "" {
			shown[k] = json.RawMessage(`"<redacted>"`)
		}
	}
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.Encode(shown)
	return strings.TrimSpace(b.String())
}
