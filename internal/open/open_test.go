package open

import (
	"bufio"
	"context"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/brettinternet/tell/internal/config"
)

func TestResolveHerdrFocus(t *testing.T) {
	cfg := config.Open{
		Herdr: config.OpenHerdr{
			App:       "com.mitchellh.ghostty",
			FocusHost: "inbox.example.com",
			Session:   "default",
			Machines:  []string{"dev-a"},
		},
	}
	lookup := func() string { return "/opt/homebrew/bin/herdr" }

	t.Run("tell scheme local workspace and tab", func(t *testing.T) {
		plan, err := Resolve(cfg, "", "tell://herdr?workspace=w1A&tab=w1A:t2", "darwin", lookup)
		if err != nil {
			t.Fatalf("Resolve failed: %v", err)
		}
		if plan.Kind != "herdr" || plan.Target != "w1A:t2" {
			t.Fatalf("unexpected plan: %#v", plan)
		}
		want := []Command{
			{Argv: []string{"/opt/homebrew/bin/herdr", "--session", "default", "workspace", "focus", "w1A"}},
			{Argv: []string{"/opt/homebrew/bin/herdr", "--session", "default", "tab", "focus", "w1A:t2"}},
			{Argv: []string{"/usr/bin/open", "-b", "com.mitchellh.ghostty"}},
		}
		if !reflect.DeepEqual(plan.Commands, want) {
			t.Fatalf("commands mismatch:\ngot:  %#v\nwant: %#v", plan.Commands, want)
		}
	})

	t.Run("https focus_host allowlisted remote machine infers workspace from pane", func(t *testing.T) {
		plan, err := Resolve(cfg, "", "https://inbox.example.com/focus/herdr?machine=dev-a&pane=w2B:p9", "darwin", lookup)
		if err != nil {
			t.Fatalf("Resolve failed: %v", err)
		}
		if plan.Kind != "herdr" || plan.Target != "dev-a:w2B:p9" {
			t.Fatalf("unexpected plan: %#v", plan)
		}
		want := []Command{
			{Argv: []string{"/opt/homebrew/bin/herdr", "--machine", "dev-a", "workspace", "focus", "w2B"}},
			{Argv: []string{"/opt/homebrew/bin/herdr", "--machine", "dev-a", "agent", "focus", "w2B:p9"}},
			{Argv: []string{"/usr/bin/open", "-b", "com.mitchellh.ghostty"}},
		}
		if !reflect.DeepEqual(plan.Commands, want) {
			t.Fatalf("commands mismatch:\ngot:  %#v\nwant: %#v", plan.Commands, want)
		}
	})

	t.Run("rejects unallowlisted machine and mismatched prefixes", func(t *testing.T) {
		if _, err := Resolve(cfg, "", "tell://herdr?machine=evil-host&workspace=w1A", "darwin", lookup); err == nil || !strings.Contains(err.Error(), "not allowlisted") {
			t.Fatalf("expected allowlist error, got %v", err)
		}
		if _, err := Resolve(cfg, "", "tell://herdr?workspace=w1A&tab=w9Z:t1", "darwin", lookup); err == nil || !strings.Contains(err.Error(), "does not match workspace") {
			t.Fatalf("expected prefix mismatch error, got %v", err)
		}
		if _, err := Resolve(cfg, "", "tell://herdr?workspace=w1A;rm", "darwin", lookup); err == nil {
			t.Fatalf("expected invalid workspace error")
		}
	})
}

func TestResolveHerdrTerminalFocus(t *testing.T) {
	cfg := config.Open{
		Herdr: config.OpenHerdr{
			App:       "com.mitchellh.ghostty",
			FocusHost: "inbox.example.com",
			Session:   "default",
			Machines:  []string{"work-a"},
		},
	}
	herdrApp := filepath.Join(t.TempDir(), "herdr-app")
	if err := os.WriteFile(herdrApp, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HERDR_APP_BIN_PATH", herdrApp)

	for _, tc := range []struct{ url, target string }{
		{"tell://herdr?terminal=t7", "t7"},
		{"https://inbox.example.com/focus/herdr?terminal=t1b", "t1b"},
		{"tell://herdr?machine=local&terminal=t7", "t7"},
		{"tell://herdr?machine=work-a&terminal=t7", "work-a/t7"},
	} {
		plan, err := Resolve(cfg, "", tc.url, "darwin", nil)
		if err != nil {
			t.Fatalf("Resolve(%s) failed: %v", tc.url, err)
		}
		want := []Command{
			{Argv: []string{herdrApp, "do", "agent.focus", "--terminal", tc.target}},
			{Argv: []string{"/usr/bin/open", "-b", "dev.herdr.app"}},
		}
		if plan.Kind != "herdr" || plan.Target != tc.target || !reflect.DeepEqual(plan.Commands, want) {
			t.Fatalf("Resolve(%s) unexpected plan: %#v", tc.url, plan)
		}
	}

	for query, wantErr := range map[string]string{
		"machine=evil-host&terminal=t7": "not allowlisted",
		"terminal=":                     "terminal ID is invalid",
		"terminal=w1A":                  "terminal ID is invalid",
		"terminal=t7;rm":                "",
		"terminal=t7%3Brm":              "terminal ID is invalid",
		"terminal=work-a%2Ft7":          "terminal ID is invalid",
		"terminal=t7&pane=w1A:p1":       "cannot be combined",
		"terminal=t7&workspace=w1A":     "cannot be combined",
		"terminal=t7&tab=w1A:t1":        "cannot be combined",
	} {
		if _, err := Resolve(cfg, "", "tell://herdr?"+query, "darwin", nil); err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Fatalf("Resolve(%s): expected error %q, got %v", query, wantErr, err)
		}
	}
}

func TestResolveSlackDeepLinks(t *testing.T) {
	cfg := config.Open{
		DefaultBrowser: "/Applications/Chromium.app",
		SlackTeams: map[string]string{
			"acme":      "T0123456789",
			"acme-grid": "E0123456789",
		},
	}

	t.Run("workspace archive thread message rewrites to slack uri", func(t *testing.T) {
		raw := "https://acme.slack.com/archives/C0123ABCD/p1712345678123456?thread_ts=1712345000.000100&cid=C0123ABCD"
		plan, err := Resolve(cfg, "", raw, "darwin", nil)
		if err != nil {
			t.Fatalf("Resolve failed: %v", err)
		}
		wantTarget := "slack://channel?team=T0123456789&id=C0123ABCD&message=1712345678.123456&thread_ts=1712345000.000100"
		if plan.Kind != "slack" || plan.Target != wantTarget {
			t.Fatalf("unexpected plan: %#v", plan)
		}
		if !reflect.DeepEqual(plan.Commands, []Command{{Argv: []string{"/usr/bin/open", wantTarget}}}) {
			t.Fatalf("unexpected commands: %#v", plan.Commands)
		}
	})

	t.Run("enterprise grid workspace archive url rewrites to slack uri", func(t *testing.T) {
		raw := "https://acme-grid.enterprise.slack.com/archives/C0123ABCD/p1712345678123456"
		plan, err := Resolve(cfg, "", raw, "darwin", nil)
		if err != nil {
			t.Fatalf("Resolve failed: %v", err)
		}
		wantTarget := "slack://channel?team=E0123456789&id=C0123ABCD&message=1712345678.123456"
		if plan.Kind != "slack" || plan.Target != wantTarget {
			t.Fatalf("unexpected plan: %#v", plan)
		}
	})

	t.Run("app.slack.com client url rewrites without slack_teams entry", func(t *testing.T) {
		raw := "https://app.slack.com/client/T99999999/C88888888/thread/C88888888-1712345000.000100"
		plan, err := Resolve(cfg, "", raw, "darwin", nil)
		if err != nil {
			t.Fatalf("Resolve failed: %v", err)
		}
		wantTarget := "slack://channel?team=T99999999&id=C88888888&message=1712345000.000100"
		if plan.Kind != "slack" || plan.Target != wantTarget {
			t.Fatalf("unexpected plan: %#v", plan)
		}
	})

	t.Run("unconfigured slack workspace falls through to browser", func(t *testing.T) {
		raw := "https://other.slack.com/archives/C0123ABCD"
		plan, err := Resolve(cfg, "", raw, "darwin", nil)
		if err != nil {
			t.Fatalf("Resolve failed: %v", err)
		}
		if plan.Kind != "browser" {
			t.Fatalf("expected browser fallback, got %#v", plan)
		}
	})
}

func TestResolveBrowserRules(t *testing.T) {
	cfg := config.Open{
		DefaultBrowser: "/Users/example/Applications/Chromium Default.app",
		Rules: []config.OpenRule{
			{
				Match:       config.OpenMatch{Hosts: []string{"github.com"}, PathPrefixes: []string{"/acme"}},
				Browser:     "/Applications/Chromium.app",
				UserDataDir: "/Users/example/Library/Application Support/Chromium-Profiles/one",
			},
			{
				Match:   config.OpenMatch{Hosts: []string{"*.work-b.example"}},
				Browser: "/Applications/Chromium.app",
				Profile: "Profile 2",
			},
		},
	}

	t.Run("path prefix boundary matches /acme/repo but not /acme-other", func(t *testing.T) {
		plan, err := Resolve(cfg, "", "https://github.com/acme/repo/pull/1", "darwin", nil)
		if err != nil {
			t.Fatalf("Resolve failed: %v", err)
		}
		want := []string{
			"/usr/bin/open", "-n", "-a", "/Applications/Chromium.app", "--args",
			"--user-data-dir=/Users/example/Library/Application Support/Chromium-Profiles/one",
			"https://github.com/acme/repo/pull/1",
		}
		if !reflect.DeepEqual(plan.Commands[0].Argv, want) {
			t.Fatalf("got %#v, want %#v", plan.Commands[0].Argv, want)
		}

		other, err := Resolve(cfg, "", "https://github.com/acme-other/repo", "darwin", nil)
		if err != nil {
			t.Fatalf("Resolve failed: %v", err)
		}
		wantDefault := []string{"/usr/bin/open", "-a", "/Users/example/Applications/Chromium Default.app", "https://github.com/acme-other/repo"}
		if !reflect.DeepEqual(other.Commands[0].Argv, wantDefault) {
			t.Fatalf("expected default browser, got %#v", other.Commands[0].Argv)
		}
	})

	t.Run("wildcard host matches subdomain but not spoofed suffix", func(t *testing.T) {
		plan, err := Resolve(cfg, "", "https://jira.work-b.example/browse/ENG-1", "darwin", nil)
		if err != nil {
			t.Fatalf("Resolve failed: %v", err)
		}
		want := []string{
			"/usr/bin/open", "-n", "-a", "/Applications/Chromium.app", "--args",
			"--profile-directory=Profile 2",
			"https://jira.work-b.example/browse/ENG-1",
		}
		if !reflect.DeepEqual(plan.Commands[0].Argv, want) {
			t.Fatalf("got %#v, want %#v", plan.Commands[0].Argv, want)
		}

		spoof, err := Resolve(cfg, "", "https://evil-work-b.example/", "darwin", nil)
		if err != nil {
			t.Fatalf("Resolve failed: %v", err)
		}
		if spoof.Commands[0].Argv[2] != "/Users/example/Applications/Chromium Default.app" {
			t.Fatalf("spoofed host matched wildcard rule: %#v", spoof.Commands[0].Argv)
		}
	})
}

func TestExecuteHerdrPaneResolvesTabAndFocusesSocket(t *testing.T) {
	tmp := t.TempDir()
	logPath := filepath.Join(tmp, "herdr.log")
	fakeHerdr := filepath.Join(tmp, "herdr")
	script := `#!/bin/sh
echo "$@" >> ` + logPath + `
if [ "$1" = "pane" ] && [ "$2" = "get" ]; then
  printf '{"result":{"pane":{"tab_id":"w1A:t4","workspace_id":"w1A"}}}\n'
fi
`
	if err := os.WriteFile(fakeHerdr, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HERDR_BIN_PATH", fakeHerdr)

	sockDir, err := os.MkdirTemp("/tmp", "ts-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "h.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	t.Setenv("HERDR_SOCKET_PATH", sockPath)

	gotReq := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		line, _ := bufio.NewReader(conn).ReadString('\n')
		gotReq <- strings.TrimSpace(line)
		_, _ = conn.Write([]byte(`{"id":"tell:pane:focus","result":{"type":"pane_info"}}` + "\n"))
	}()

	plan, err := Execute(context.Background(), 5*time.Second, config.Open{}, "", "tell://herdr?pane=w1A:p7", "linux")
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if len(plan.Commands) != 2 {
		t.Fatalf("expected workspace + resolved tab commands, got %#v", plan.Commands)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.TrimSpace(string(data))
	want := "pane get w1A:p7\nworkspace focus w1A\ntab focus w1A:t4"
	if got != want {
		t.Fatalf("fake herdr invocations:\ngot:\n%s\nwant:\n%s", got, want)
	}
	select {
	case req := <-gotReq:
		if !strings.Contains(req, `"method":"pane.focus"`) || !strings.Contains(req, `"pane_id":"w1A:p7"`) {
			t.Fatalf("unexpected socket request: %s", req)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for pane.focus socket request")
	}
}
