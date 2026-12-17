//go:build live

package gw

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestLiveSystemdProcessRecovery(t *testing.T) {
	exe := copyBinary(t)
	base := installation(t)
	t.Setenv("AI_COMMAND_GATEWAY_CONFIG", base) // inherited by the gateway child
	token, err := readToken(base, "local")
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	put(t, base, "config.yml", strings.NewReplacer("127.0.0.1:8765", addr, "[system-info]", "[follower]").Replace(starter(t, "config.yml")))
	put(t, base, "apps.d/follower.yml", `description: Keep a journal marker alive
exec: /usr/bin/tail
args: ["--verbose", "--follow", "/dev/null"]
profiles: [limits]
`)
	put(t, base, "profiles.d/limits.conf", "[Service]\nRuntimeMaxSec=45s\nTimeoutStopSec=2s\n")

	s := NewSystemd("127.0.0.1:1")
	// Units outlive the gateway: release those this test launched.
	var launched []string
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
		defer cancel()
		for _, id := range launched {
			if err := s.Release(ctx, id); err != nil {
				t.Errorf("release %s: %v", id, err)
			}
		}
	})
	h := &http.Client{Transport: &http.Transport{}, Timeout: opTimeout + 5*time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer h.CloseIdleConnections()
	client := liveClient{baseURL: "http://" + addr, token: token, http: h}
	ctx := t.Context()
	kill := startRecoveryGateway(t, exe, addr)
	var job Job
	if err := client.request(ctx, "POST", "/apps/follower/run?wait=0s", []byte(`{}`), &job); err != nil {
		t.Fatal(err)
	}
	if !jobIDPattern.MatchString(job.ID) || job.Status != "running" || job.App != "follower" {
		t.Fatalf("launch: %+v", job)
	}
	launched = append(launched, job.ID)
	waitLiveUnit(t, s, job.ID, "running") // Includes tail's journal marker.
	original := liveInvocation(t, job.ID)
	kill()
	h.CloseIdleConnections()
	if got := liveInvocation(t, job.ID); got != original {
		t.Fatalf("gateway down: invocation changed from %s to %s", original, got)
	}

	startRecoveryGateway(t, exe, addr)
	path := "/jobs/" + job.ID
	var recovered Job
	if err := client.request(ctx, "GET", path, nil, &recovered); err != nil || recovered.ID != job.ID || recovered.Status != "running" || recovered.App != job.App {
		t.Fatalf("recovered status: %+v, %v", recovered, err)
	}
	var logs Output
	if err := client.request(ctx, "GET", path+"/logs", nil, &logs); err != nil || !strings.Contains(logs.Text, "==> /dev/null <==") {
		t.Fatalf("recovered logs: %+v, %v", logs, err)
	}
	// The job's parameters were stored with the unit, so a restart works.
	var restarting Job
	if err := client.request(ctx, "POST", path+"/restart", nil, &restarting); err != nil || restarting.Status != "restarting" {
		t.Fatalf("restart: %+v, %v", restarting, err)
	}
	var old Job
	for range 100 {
		if err := client.request(ctx, "GET", path, nil, &old); err != nil || old.ReplacedBy != "" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if old.Status != "stopped" || old.ReplacedBy == "" || old.RestartError != "" {
		t.Fatalf("after restart: %+v", old)
	}
	launched = append(launched, old.ReplacedBy)
	waitLiveUnit(t, s, old.ReplacedBy, "running")
	path = "/jobs/" + old.ReplacedBy
	job.ID = old.ReplacedBy
	var stopped Job
	if err := client.request(ctx, "POST", path+"/stop", nil, &stopped); err != nil || stopped.ID != job.ID || stopped.Status != "stopping" {
		t.Fatalf("stop: %+v, %v", stopped, err)
	}
	waitLiveUnit(t, s, job.ID, "lost")
	// The gateway's refresh loop records the stop.
	for range 50 {
		if err := client.request(ctx, "GET", path, nil, &stopped); err != nil || stopped.Status == "stopped" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if stopped.Status != "stopped" {
		t.Fatalf("after stop: %+v", stopped)
	}
}

// Wait for this child's post-bind announcement before sending a bearer token.
// A different listener could have claimed the port since we released it.
func startRecoveryGateway(t *testing.T, exe, addr string) func() {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	cmd := exec.Command(exe)
	cmd.Stdout, cmd.Stderr = w, os.Stderr
	err = cmd.Start()
	w.Close()
	if err != nil {
		t.Fatal(err)
	}
	kill := func() {
		t.Helper()
		if cmd.ProcessState != nil {
			return
		}
		if err := cmd.Process.Kill(); err != nil {
			t.Error(err)
		}
		var exit *exec.ExitError
		if err := cmd.Wait(); !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Fatalf("expected gateway killed by SIGKILL, got %v", err)
		}
	}
	t.Cleanup(kill)
	if err := r.SetReadDeadline(time.Now().Add(15 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(r).ReadString('\n'); err != nil || line != "Serving on "+addr+"\n" {
		t.Fatalf("gateway readiness on %s: %q, %v", addr, line, err)
	}
	return kill
}

func liveInvocation(t *testing.T, id string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	out, err := runTool(ctx, "systemctl", "--user", "show", "--no-pager", "--property=ActiveState,SubState,InvocationID,MainPID", unit(id))
	if err != nil {
		t.Fatal(err)
	}
	props := map[string]string{}
	for line := range strings.SplitSeq(out.Text, "\n") {
		key, value, _ := strings.Cut(line, "=")
		props[key] = value
	}
	pid, err := strconv.Atoi(props["MainPID"])
	if err != nil || pid <= 0 || props["InvocationID"] == "" || props["ActiveState"] != "active" || props["SubState"] != "running" {
		t.Fatalf("%s: expected live invocation, got %s", unit(id), out.Text)
	}
	return props["InvocationID"] + "/" + props["MainPID"]
}

// liveClient is a minimal bearer-token JSON client for the gateway API.
type liveClient struct {
	baseURL, token string
	http           *http.Client
}

func (c liveClient) request(ctx context.Context, method, path string, body []byte, result any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	dec := json.NewDecoder(res.Body)
	if res.StatusCode/100 != 2 {
		var problem struct {
			Error string `json:"error"`
		}
		if dec.Decode(&problem) != nil || problem.Error == "" {
			return fmt.Errorf("gateway returned HTTP %d", res.StatusCode)
		}
		return fmt.Errorf("gateway HTTP %d: %s", res.StatusCode, problem.Error)
	}
	return dec.Decode(result)
}
