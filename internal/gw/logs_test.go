package gw

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func waitJournalMarker(ctx context.Context, s Systemd, id, marker string) (int, error) {
	_, n, err := waitProbeOutput(ctx, s, id, func(text string) bool {
		return slices.Contains(strings.Split(text, "\n"), marker)
	})
	return n, err
}

// A finished unit has an exit status, but journald may not yet have indexed
// its stdout. Only retry successful reads; never broaden the unit selector.
func waitProbeOutput(ctx context.Context, s Systemd, id string, match func(string) bool) (string, int, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	var last string
	for n := 1; ; n++ {
		out, err := s.Logs(ctx, id, 100, "")
		if err != nil {
			// The probe deadline cancels journalctl, not the application.
			if ctx.Err() != nil {
				return last, n, ctx.Err()
			}
			return last, n, err
		}
		last = out.Text
		if match(last) {
			return last, n, nil
		}
		select {
		case <-ctx.Done():
			return last, n, ctx.Err()
		case <-tick.C:
		}
	}
}

func TestJournalMarkerReadiness(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := systemFixture(t)
		calls := 0
		s.command = func(_ context.Context, _ string, args ...string) (Output, error) {
			if !slices.Contains(args, "_SYSTEMD_USER_UNIT="+unit("abc")) {
				t.Fatal(args)
			}
			calls++
			switch calls {
			case 1:
				return Output{}, nil
			case 2:
				return Output{Text: `{"__CURSOR":"a","MESSAGE":"not-marker"}`}, nil
			default:
				return Output{Text: `{"__CURSOR":"b","MESSAGE":"marker"}`}, nil
			}
		}
		if n, err := waitJournalMarker(t.Context(), s, "abc", "marker"); err != nil || n != 3 {
			t.Fatalf("delayed marker: reads=%d, err=%v", n, err)
		}
		start := time.Now()
		if _, err := waitJournalMarker(t.Context(), s, "abc", "absent"); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 3*time.Second {
			t.Fatalf("missing marker: duration=%v, err=%v", time.Since(start), err)
		}
		failure := errors.New("journal unavailable")
		s.command = func(context.Context, string, ...string) (Output, error) { return Output{}, failure }
		if n, err := waitJournalMarker(t.Context(), s, "abc", "marker"); !errors.Is(err, failure) || n != 1 {
			t.Fatalf("journal failure: reads=%d, err=%v", n, err)
		}
	})
}

func TestJournalPages(t *testing.T) {
	s := systemFixture(t)
	const first = `{"__CURSOR":"s=a;i=1","MESSAGE":"one"}` + "\n"
	const second = `{"__CURSOR":"s=a;i=2","MESSAGE":[116,119,111]}` + "\n"
	calls := 0
	s.command = func(_ context.Context, tool string, args ...string) (Output, error) {
		calls++
		// Both initial and cursor reads need the same two alternatives. An
		// extra '+' would let a UID, transport or identifier match on its own.
		want := []string{"_SYSTEMD_USER_UNIT=aicmdgateway-1-abc.service", "+",
			"_UID=" + strconv.Itoa(os.Getuid()), "_TRANSPORT=stdout", "SYSLOG_IDENTIFIER=aicmdgateway-1-abc.service"}
		firstMatch := slices.IndexFunc(args, func(arg string) bool { return !strings.HasPrefix(arg, "--") })
		if tool != "journalctl" || !slices.Contains(args, "--user") || firstMatch < 0 || !slices.Equal(args[firstMatch:], want) {
			t.Fatalf("unexpected journal scope: %v", args)
		}
		switch calls {
		case 1:
			if !slices.Contains(args, "--lines=1") {
				t.Fatal(args)
			}
			return Output{Text: first}, nil
		case 2:
			if !slices.Contains(args, "--lines=+1") || !slices.Contains(args, "--after-cursor=s=a;i=1") {
				t.Fatal(args)
			}
			return Output{Text: second}, nil
		case 3:
			return Output{}, nil
		default:
			t.Fatal("unexpected journal access")
			return Output{}, nil
		}
	}
	a, err := s.Logs(t.Context(), "abc", 1, "")
	if err != nil || a.Cursor == "" || a.Text != "one\n" {
		t.Fatal(a, err)
	}
	b, err := s.Logs(t.Context(), "abc", 1, a.Cursor)
	if err != nil || b.Cursor == a.Cursor || b.Text != "two\n" {
		t.Fatal(b, err)
	}
	c, err := s.Logs(t.Context(), "abc", 1, b.Cursor)
	if err != nil || c.Cursor != b.Cursor || c.Text != "" {
		t.Fatal(c, err)
	}
	for _, bad := range []string{"!", base64.RawURLEncoding.EncodeToString([]byte("\x00")), strings.Repeat("a", 1500)} {
		if _, err := s.Logs(t.Context(), "abc", 10, bad); !errors.Is(err, errInvalidCursor) {
			t.Fatal(err)
		}
	}
	big := `{"__CURSOR":"s=b","MESSAGE":"` + strings.Repeat("B", outputLimit) + `"}` + "\n"
	for _, raw := range []Output{{Text: first + big}, {Text: first + `{"bad`, Truncated: true}} {
		page, err := journalPage(raw, "")
		if err != nil || page.Cursor != a.Cursor || page.Text != a.Text || !page.Truncated {
			t.Fatal("wrong resume boundary", err)
		}
	}
	page, err := journalPage(Output{Text: big}, a.Cursor)
	if err != nil || page.Cursor == a.Cursor || len(page.Text) != outputLimit || !page.Truncated {
		t.Fatal("oversized record did not advance", err)
	}
	for _, line := range []string{`{}`, `{"__CURSOR":"c","MESSAGE":[999]}`, `{"__CURSOR":"c","MESSAGE":false}`, "not json"} {
		if _, err := journalPage(Output{Text: line}, ""); err == nil {
			t.Error("accepted", line)
		}
	}
}
