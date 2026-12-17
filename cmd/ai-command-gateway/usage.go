package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/KopiasCsaba/ai-command-gateway/internal/gw"
)

const usage = `AI Command Gateway
ai-command-gateway [--config PATH] [COMMAND]
  (none), help       Show this help
  init [DIR]         Write the starter configuration (default location or DIR)
  serve              Serve the API on loopback (logs each request to stdout)
  check              Validate the configuration; missing executables are warnings
  explain APP JSON   Print the argv, env and systemd properties for run parameters
  test [APP...]      Run each app's test: block through systemd (PASS/FAIL/SKIP)
  curl [APP]         Print ready-to-paste curl commands for the API
  skill [CLIENT]     Print the SKILL.md that serve writes to the client's skill_files
  version
Config: --config PATH (file or directory), else $AI_COMMAND_GATEWAY_CONFIG, else
$XDG_CONFIG_HOME/ai-command-gateway (default ~/.config/ai-command-gateway).`

// printFirstRun tells the operator what was created and how to try it.
func printFirstRun(w io.Writer, i *gw.Initialized) {
	fmt.Fprintf(w, `Created a starter configuration in %[1]s
  config.yml, apps.d/ (system-info enabled, the rest NAME.disabled.yml), profiles.d/
  token for client %[2]q: %[3]s
  (also in %[4]s)

Start the gateway with: ai-command-gateway serve
With the gateway running, try these (JOB_ID comes from the run response):

`, i.Dir, i.Client, i.Token, filepath.Join(i.Dir, gw.TokensDir, i.Client))
	curlLines(w, "http://"+i.Listen, `-H "Authorization: Bearer `+i.Token+`"`, []runLine{{"system-info", `{"params": {}}`}})
	fmt.Fprint(w, "Validate the configuration any time with: ai-command-gateway check\n")
	fmt.Fprint(w, "Print these lines for any app (token read from its file): ai-command-gateway curl [APP]\n")
	fmt.Fprint(w, "Give an agent a skill for this gateway: list its SKILL.md path under skill_files in config.yml (written on every serve start)\n\n")
}

// runLine is the body to run one app with.
type runLine struct{ app, body string }

// curlLines prints the commands for listing apps, running them and managing the jobs.
func curlLines(w io.Writer, url, auth string, runs []runLine) {
	fmt.Fprintf(w, "# List available apps\n\n    curl -sS %s %s/apps\n\n", auth, url)
	for _, r := range runs {
		fmt.Fprintf(w, "# Run %s\n\n    curl -sS -X POST %s -d '%s' '%s/apps/%s/run?wait=3s'\n\n", r.app, auth, r.body, url, r.app)
	}
	fmt.Fprintf(w, `# List your jobs

    curl -sS %[1]s %[2]s/jobs

# Check job status

    curl -sS %[1]s %[2]s/jobs/JOB_ID

# Show the last 20 log entries

    curl -sS %[1]s '%[2]s/jobs/JOB_ID/logs?tail=20'

# Stop a job

    curl -sS -X POST %[1]s %[2]s/jobs/JOB_ID/stop

# Restart a job with the same parameters

    curl -sS -X POST %[1]s %[2]s/jobs/JOB_ID/restart

`, auth, url)
}

// printSkill prints the SKILL.md of one client (default: "local", else the
// first): the same text serve writes to the client's skill_files.
func printSkill(w io.Writer, cfg *gw.Config, args []string) error {
	client := defaultClient(cfg)
	if len(args) > 0 {
		client = args[0]
	}
	text, err := cfg.Skill(client, gw.SkillName)
	if err != nil {
		return err
	}
	_, err = io.WriteString(w, text)
	return err
}

// writeSkills writes every client's skill_files and logs one line per file.
// A failure is only a warning: the gateway still starts.
func writeSkills(w io.Writer, cfg *gw.Config) {
	for _, r := range cfg.WriteSkills() {
		if r.Err != nil {
			fmt.Fprintf(w, "warning: skill file %s for client %s not written: %s\n", gw.TildePath(r.Path), r.Client, tildeError(r.Err))
			continue
		}
		apps := 0
		for _, name := range cfg.Clients[r.Client].Apps {
			if cfg.Apps[name] != nil {
				apps++
			}
		}
		their := "their"
		if apps == 1 {
			their = "its"
		}
		fmt.Fprintf(w, "updated %s: client %q, %s with %s parameters\n", gw.TildePath(r.Path), r.Client, count(apps, "app"), their)
	}
}

// tildeError shows the paths inside a file error with ~ for the home directory.
func tildeError(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Op + " " + gw.TildePath(pe.Path) + ": " + pe.Err.Error()
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		return le.Op + " " + gw.TildePath(le.Old) + " " + gw.TildePath(le.New) + ": " + le.Err.Error()
	}
	return err.Error()
}

func defaultClient(cfg *gw.Config) string {
	if _, ok := cfg.Clients[gw.StarterOwner]; ok {
		return gw.StarterOwner
	}
	return slices.Sorted(maps.Keys(cfg.Clients))[0]
}

// printCurl prints curl commands for the default client ("local", else the
// first one): with an app name for that app, else one run line for every app
// the client may run. The token path is absolute so the lines work anywhere.
func printCurl(w io.Writer, cfg *gw.Config, args []string) error {
	client := defaultClient(cfg)
	names := cfg.Clients[client].Apps
	if len(args) > 0 {
		if !slices.Contains(names, args[0]) || cfg.Apps[args[0]] == nil {
			return fmt.Errorf("client %s has no app %q", client, args[0])
		}
		names = args[:1]
	}
	var runs []runLine
	for _, name := range names {
		app := cfg.Apps[name]
		if app == nil {
			continue
		}
		var body strings.Builder
		enc := json.NewEncoder(&body)
		enc.SetEscapeHTML(false) // keep <name> placeholders readable
		if err := enc.Encode(map[string]any{"params": runParams(app)}); err != nil {
			return err
		}
		runs = append(runs, runLine{name, strings.ReplaceAll(strings.TrimSpace(body.String()), "'", `'\''`)})
	}
	dir, err := filepath.Abs(cfg.Dir)
	if err != nil {
		return err
	}
	auth := `-H "Authorization: Bearer $(cat ` + filepath.Join(dir, gw.TokensDir, client) + `)"`
	curlLines(w, "http://"+cfg.Listen, auth, runs)
	return nil
}

// runParams returns the parameters of an example run: those of the app's test
// block, else each required parameter with its default or a <name> placeholder.
func runParams(app *gw.App) map[string]any {
	if app.Test != nil && len(app.Test.Params) > 0 {
		return app.Test.Params
	}
	body := map[string]any{}
	for name, p := range app.Params {
		if p.Required {
			body[name] = p.Default
			if p.Default == nil {
				body[name] = "<" + name + ">"
			}
		}
	}
	return body
}
