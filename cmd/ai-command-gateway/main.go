package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/KopiasCsaba/ai-command-gateway/internal/gw"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "0.8.0"

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "ai-command-gateway:", err)
		os.Exit(1)
	}
}
func run(args []string, w io.Writer) error {
	path, _, args, err := configPath(args)
	if err != nil {
		return err
	}
	cmd := ""
	if len(args) > 0 {
		cmd = args[0]
	}
	// Each command validates its own arguments.
	switch cmd {
	case "", "-h", "--help", "help", "version":
		if len(args) > 1 {
			return errors.New(usage)
		}
		if cmd == "version" {
			fmt.Fprintln(w, version)
		} else {
			fmt.Fprintf(w, "AI Command Gateway %s\n%s\n", version, strings.TrimPrefix(usage, "AI Command Gateway\n"))
		}
		return nil
	case "serve":
		if len(args) != 1 {
			return errors.New(usage)
		}
	case "test": // any number of app names
	case "init":
		if len(args) > 2 {
			return errors.New(usage)
		}
	case "curl", "skill":
		if len(args) > 2 {
			return errors.New(usage)
		}
	case "check":
		if len(args) != 1 {
			return errors.New(usage)
		}
	case "explain":
		if len(args) != 3 {
			return errors.New(usage)
		}
	default:
		return errors.New(usage)
	}
	if os.Geteuid() == 0 {
		return errors.New("run as an unprivileged user, not root")
	}
	if cmd == "init" && len(args) == 2 {
		path = args[1]
	}
	if cmd == "init" {
		created, err := gw.Init(path)
		if err != nil {
			return err
		}
		if created != nil {
			printFirstRun(w, created)
		}
	}
	cfg, err := gw.LoadConfig(path)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w (create a configuration with: ai-command-gateway init)", err)
	}
	if err != nil {
		return err
	}
	r := gw.NewSystemd(cfg.Port)
	switch cmd {
	case "init", "check":
		fmt.Fprintf(w, "Configuration valid: %s, %s, %s (%s)\n", count(len(cfg.Apps), "app"), count(len(cfg.Profiles), "profile"), count(len(cfg.Clients), "client"), cfg.Dir)
		for _, problem := range cfg.Problems() {
			fmt.Fprintln(w, "warning:", problem)
		}
		return nil
	case "curl":
		return printCurl(w, cfg, args[1:])
	case "skill":
		return printSkill(w, cfg, args[1:])
	case "explain":
		app := cfg.Apps[args[1]]
		if app == nil {
			return errors.New("unknown app")
		}
		params, err := gw.ParseParams([]byte(args[2]))
		if err != nil {
			return err
		}
		inv, err := gw.BuildInvocation(app, params)
		if err != nil {
			return err
		}
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(struct {
			gw.Invocation
			Properties []string `json:"properties"`
		}{inv, app.SystemdProperties()})
	case "test":
		if err := r.Manager(); err != nil {
			return err
		}
		results, err := gw.RunTests(context.Background(), r, cfg.Apps, args[1:], 200*time.Millisecond)
		if err != nil {
			return err
		}
		if gw.WriteResults(w, results) {
			return errors.New("some tests failed")
		}
		return nil
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return serve(ctx, cfg, r, w)
}

// host is what serve needs from the operating-system layer.
type host interface {
	gw.Runner
	Manager() error
}

// serve runs the API until ctx is canceled, then drains in-flight requests.
func serve(ctx context.Context, cfg *gw.Config, r host, w io.Writer) error {
	if err := r.Manager(); err != nil {
		return err
	}
	// Bind first: a second gateway on the same address must not touch the jobs.
	var listeners []net.Listener
	defer func() {
		for _, l := range listeners {
			l.Close()
		}
	}()
	var bound []string
	for _, addr := range cfg.Addrs() {
		l, err := net.Listen("tcp", addr)
		if err != nil {
			return err
		}
		listeners = append(listeners, l)
		bound = append(bound, l.Addr().String())
	}
	store, err := gw.Open(r, cfg.MaxRunning, cfg.MaxHistory)
	if err != nil {
		return err
	}
	for _, problem := range cfg.Problems() {
		fmt.Fprintln(w, "warning:", problem)
	}
	// The configuration is read only at start, so the files match this gateway.
	writeSkills(w, cfg)
	server := gw.NewServer(gw.NewLoggingHandler(cfg, store, r, w))
	done := make(chan struct{})
	defer close(done)
	go func() {
		tick := time.NewTicker(300 * time.Millisecond)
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
	fmt.Fprintf(w, "AI Command Gateway %s serving on %s\n", version, strings.Join(bound, ", "))
	go func() {
		select {
		case <-ctx.Done():
			// Running jobs belong to the user manager and keep running.
			stop, cancel := context.WithTimeout(context.Background(), gw.ShutdownGrace)
			defer cancel()
			if server.Shutdown(stop) != nil {
				server.Close()
			}
		case <-done:
		}
	}()
	errs := make(chan error, len(listeners))
	for _, l := range listeners {
		go func() { errs <- server.Serve(l) }()
	}
	// One failing listener stops the others, so the gateway never runs half up.
	var first error
	for range listeners {
		if err := <-errs; !errors.Is(err, http.ErrServerClosed) && first == nil {
			first = err
			server.Close()
		}
	}
	return first
}

// configPath consumes a leading --config PATH (or --config=PATH) and returns
// the settings location: that path, $AI_COMMAND_GATEWAY_CONFIG, or the XDG default
// directory. explicit is true unless the default was chosen.
func configPath(args []string) (path string, explicit bool, rest []string, err error) {
	rest = args
	if len(rest) > 0 && rest[0] == "--config" {
		if len(rest) < 2 || rest[1] == "" {
			return "", false, nil, errors.New("--config needs a path")
		}
		return rest[1], true, rest[2:], nil
	}
	if len(rest) > 0 && strings.HasPrefix(rest[0], "--config=") {
		return strings.TrimPrefix(rest[0], "--config="), true, rest[1:], nil
	}
	if env := os.Getenv("AI_COMMAND_GATEWAY_CONFIG"); env != "" {
		return env, true, rest, nil
	}
	path, err = gw.DefaultDir()
	return path, false, rest, err
}

// count formats n with a singular or plural noun, e.g. "1 app", "2 apps".
func count(n int, noun string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", noun)
	}
	return fmt.Sprintf("%d %ss", n, noun)
}
