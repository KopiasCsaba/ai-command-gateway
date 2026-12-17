package gw

import (
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestConcurrentRateLimit(t *testing.T) {
	limit := clientLimits(map[string]Client{"local": {RequestsPerMinute: new(5)}})["local"]
	start := time.Now()
	var accepted atomic.Int32
	var group sync.WaitGroup
	for range 40 {
		group.Go(func() {
			if limit.allow(start) {
				accepted.Add(1)
			}
		})
	}
	group.Wait()
	if accepted.Load() != 5 || limit.allow(start.Add(time.Minute-time.Nanosecond)) || !limit.allow(start.Add(time.Minute)) {
		t.Fatal("unexpected rate limit or expiration")
	}
	base := installation(t)
	for _, n := range []string{"-1", "0", "6001"} {
		put(t, base, "config.yml", strings.Replace(starter(t, "config.yml"), "requests_per_minute: 120", "requests_per_minute: "+n, 1))
		if _, err := LoadConfig(base); err == nil {
			t.Errorf("invalid request limit %s", n)
		}
	}
}

func TestHTTPRateLimitPreservesStop(t *testing.T) {
	r := &testRunner{State: "running"}
	req, _ := testHTTP(t, r)
	var job Job
	if err := json.Unmarshal([]byte(req("local", "POST", "/apps/system-info/run?wait=0s", "{}", 202)), &job); err != nil {
		t.Fatal(err)
	}
	for range 119 {
		req("local", "GET", "/apps", "", 200)
	}
	req("local", "GET", "/jobs/"+job.ID+"/logs", "", 429)
	req("local", "POST", "/apps/system-info/run", "{}", 429)
	req("other", "GET", "/apps", "", 200)
	req("local", "POST", "/jobs/"+job.ID+"/stop", "", 202)
	if r.Stops.Load() != 1 || r.Starts.Load() != 1 || r.LogCalls.Load() != 0 {
		t.Fatal("rate limit did not guard the execution layer")
	}
}

func TestStopHasOwnBudgetAndSkipsRefresh(t *testing.T) {
	r := &testRunner{State: "running"}
	req, _ := testHTTP(t, r)
	var job Job
	if err := json.Unmarshal([]byte(req("local", "POST", "/apps/system-info/run?wait=0s", "{}", 202)), &job); err != nil {
		t.Fatal(err)
	}
	req("local", "POST", "/jobs/"+job.ID+"/stop", "", 202)
	calls := r.StatusCalls.Load()
	for range 119 {
		req("local", "POST", "/jobs/"+job.ID+"/stop", "", 202)
	}
	if r.StatusCalls.Load() != calls || r.Stops.Load() != 1 {
		t.Fatalf("repeated stops of a stopping job queried the unit: %d -> %d", calls, r.StatusCalls.Load())
	}
	req("local", "POST", "/jobs/"+job.ID+"/stop", "", 429)
	req("local", "GET", "/apps", "", 200)
}
