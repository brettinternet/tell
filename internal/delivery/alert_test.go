package delivery

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/brettinternet/tell/internal/config"
)

// Only an explicit click may report acknowledged; anything else must let a
// cascade escalate or report failure.
func TestAlertResultParsing(t *testing.T) {
	for name, test := range map[string]struct {
		code           int
		stdout, stderr string
		outcome        string
		reason         string
	}{
		"clicked":           {0, "button returned:Acknowledge, gave up:false\n", "", "accepted", ""},
		"gave up":           {0, "button returned:, gave up:true\n", "", "not_sent", "unacknowledged"},
		"cancelled":         {1, "", "execution error: User canceled. (-128)", "not_sent", "unacknowledged"},
		"no gui":            {1, "", "execution error: No user interaction allowed. (-1713)", "not_sent", "no_user_interaction"},
		"other error":       {1, "", "execution error: something (-1728)", "failed", "provider_failure"},
		"unexpected output": {0, "button returned:Acknowledge", "", "failed", "provider_failure"},
	} {
		result := dialogResult(test.code, []byte(test.stdout), []byte(test.stderr))
		if result.Outcome != test.outcome || resultReason(result) != test.reason || result.Acknowledged != (test.outcome == "accepted") {
			t.Errorf("dialog %s: %+v", name, result)
		}
	}
	for name, test := range map[string]struct {
		code    int
		stdout  string
		outcome string
	}{
		"action":           {0, "42\nack\n", "accepted"},
		"closed":           {0, "42\n", "not_sent"},
		"id is not action": {0, "ack\n", "not_sent"},
		"failure":          {1, "42\nack\n", "failed"},
	} {
		result := actionResult(test.code, test.stdout)
		if result.Outcome != test.outcome || result.Acknowledged != (test.outcome == "accepted") {
			t.Errorf("notify-send %s: %+v", name, result)
		}
	}
	for version, want := range map[string]bool{"notify-send 0.7.9": false, "notify-send 0.7.10": true, "notify-send 0.8.3": true, "garbage": false} {
		if notifySendSupportsActions(version) != want {
			t.Errorf("version %q", version)
		}
	}
}

// A human wait longer than --timeout must not starve later cascade steps, and
// message text reaches the provider only as argv.
func TestAlertWaitOutsideTimeoutBudget(t *testing.T) {
	dir := t.TempDir()
	record := filepath.Join(dir, "args")
	t.Setenv("PATH", dir)
	t.Setenv("FIXTURE_RECORD", record)
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\nprintf '%s\\000' \"$@\" > \"$FIXTURE_RECORD\"\n/bin/sleep 1\n"+body+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write("osascript", "echo 'button returned:, gave up:true'")
	write("notify-send", "echo 7")
	cfg := config.Config{Timeout: "500ms", Notify: config.Notify{Via: "alert", Steps: []config.NotifyStep{{Via: "alert", Wait: "2s"}, {Via: "stderr"}}}, Secrets: config.Secrets{Policy: "off"}}
	message := Message{Title: "-title ' \" \\\nnext", Body: "--body ' \" \\\n$(no-shell)", Type: "info"}
	// Exclude first-use secret-rule initialization from this provider-wait test.
	// The 500ms budget still leaves room for per-step scans under the race
	// detector on loaded CI runners while staying below the 1s provider run.
	if _, _, reason := PrepareMessage(message, cfg.Secrets.Policy); reason != "" {
		t.Fatalf("prepare: %s", reason)
	}
	stderr := &strings.Builder{}
	result := Notify(context.Background(), cfg, message, stderr)
	if result.Outcome != "accepted" || result.Route != "stderr" || len(result.Attempts) != 2 || result.Attempts[0].Reason != "unacknowledged" {
		t.Fatalf("cascade: %+v", result)
	}
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
	want := []string{"--", message.Title, message.Body}
	if runtime.GOOS == "darwin" {
		want = append(want, "2")
	}
	if !reflect.DeepEqual(got[len(got)-len(want):], want) {
		t.Fatalf("argv: %q", got)
	}

	// Without a wait, the same provider exceeds the budget.
	result = notifyAlert(context.Background(), 100*time.Millisecond, 0, message, "darwin")
	if result.Outcome != "uncertain" {
		t.Fatalf("bounded provider: %+v", result)
	}
}

// Cancelling a Linux alert after notify-send prints the notification ID must
// still close the persistent notification with a detached bounded context.
func TestNotifyAlertLinuxClosesNotificationOnCancel(t *testing.T) {
	dir := t.TempDir()
	readyFile := filepath.Join(dir, "id-printed")
	closedFile := filepath.Join(dir, "gdbus-args")
	t.Setenv("PATH", dir)
	notifySend := "#!/bin/sh\nprintf '42\\n'\n: > " + readyFile + "\n/bin/sleep 30\n"
	gdbus := "#!/bin/sh\nprintf '%s\\000' \"$@\" > " + closedFile + "\n"
	if err := os.WriteFile(filepath.Join(dir, "notify-send"), []byte(notifySend), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "gdbus"), []byte(gdbus), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(readyFile); err == nil {
				cancel()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	result := notifyAlertLinux(ctx, 2*time.Second, 30*time.Second, Message{Title: "Disk full", Body: "99%", Type: "failure"})
	if result.Outcome != "uncertain" || resultReason(result) != "cancelled" {
		t.Fatalf("expected uncertain/cancelled, got %+v", result)
	}
	data, err := os.ReadFile(closedFile)
	if err != nil {
		t.Fatalf("CloseNotification was not invoked on cancel: %v", err)
	}
	got := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
	want := []string{
		"call", "--session",
		"--dest", "org.freedesktop.Notifications",
		"--object-path", "/org/freedesktop/Notifications",
		"--method", "org.freedesktop.Notifications.CloseNotification",
		"42",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("gdbus argv = %q, want %q", got, want)
	}
}
