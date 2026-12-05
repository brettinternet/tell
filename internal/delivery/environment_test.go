package delivery

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/brettinternet/tell/internal/config"
)

// Third-party provider subprocesses must not inherit configured outbound or
// inbound credential environment variables, while apprise steps using urls_env
// (including urls_env: APPRISE_URLS) still receive their target URLs.
func TestProviderSubprocessesStripOutboundSecrets(t *testing.T) {
	dir := t.TempDir()
	envDir := filepath.Join(dir, "envs")
	if err := os.Mkdir(envDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cmdScript := filepath.Join(dir, "capture")
	if err := os.WriteFile(cmdScript, []byte("#!/bin/sh\nenv > "+filepath.Join(envDir, "cmd.$$")+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	appriseScript := filepath.Join(dir, "apprise")
	if err := os.WriteFile(appriseScript, []byte("#!/bin/sh\nenv > "+filepath.Join(envDir, "apprise.$$")+"\nprintf '1. service\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("KEEP_ME", "visible-value")
	t.Setenv("SLACK_APP_TOKEN", "slack-secret")
	t.Setenv("GH_WEBHOOK_SECRET", "gh-secret")
	t.Setenv("PO_TOKEN", "po-token-secret")
	t.Setenv("PO_USER", "po-user-secret")
	t.Setenv("SHOUTRRR_URLS", "ntfy://ntfy.sh/secret")
	t.Setenv("CUSTOM_APPRISE_URLS", "mailto://user:pass@example.com")
	t.Setenv("APPRISE_URLS", "mailto://direct:pass@example.com")

	baseCfg := config.Config{
		Project: dir,
		Timeout: "5s",
		Secrets: config.Secrets{Policy: "redact"},
		Listen: config.Listen{
			Slack:  &config.Slack{AppTokenEnv: "SLACK_APP_TOKEN"},
			GitHub: &config.GitHub{SecretEnv: "GH_WEBHOOK_SECRET"},
		},
		Pushover: config.Pushover{TokenEnv: "PO_TOKEN", UserEnv: "PO_USER"},
		Shoutrrr: config.Shoutrrr{UrlsEnv: "SHOUTRRR_URLS"},
		Notify: config.Notify{
			Command: []string{cmdScript},
			Levels: map[string]config.NotifyLevel{
				"high": {Steps: []config.NotifyStep{{Via: "apprise", UrlsEnv: "CUSTOM_APPRISE_URLS"}}},
				"low":  {Steps: []config.NotifyStep{{Via: "apprise", UrlsEnv: "APPRISE_URLS"}}},
			},
		},
	}

	clearDumps := func(t *testing.T) {
		t.Helper()
		entries, err := os.ReadDir(envDir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if err := os.Remove(filepath.Join(envDir, entry.Name())); err != nil {
				t.Fatal(err)
			}
		}
	}
	readDumps := func(t *testing.T) string {
		t.Helper()
		entries, err := os.ReadDir(envDir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) == 0 {
			t.Fatal("no subprocess env dumps recorded")
		}
		var combined strings.Builder
		for _, entry := range entries {
			data, err := os.ReadFile(filepath.Join(envDir, entry.Name()))
			if err != nil {
				t.Fatal(err)
			}
			combined.Write(data)
		}
		return combined.String()
	}

	t.Run("notify.command strips all configured secrets", func(t *testing.T) {
		clearDumps(t)
		cfg := baseCfg
		cfg.Notify.Via = "command"
		res := Notify(context.Background(), cfg, Message{Title: "t", Body: "b", Type: "info"}, &strings.Builder{})
		if res.Outcome != "accepted" {
			t.Fatalf("command notify failed: %+v", res)
		}
		got := readDumps(t)
		if !strings.Contains(got, "KEEP_ME=visible-value") {
			t.Fatal("missing non-secret env var KEEP_ME")
		}
		for _, secret := range []string{
			"slack-secret", "gh-secret", "po-token-secret", "po-user-secret",
			"ntfy://ntfy.sh/secret", "mailto://user:pass@example.com", "mailto://direct:pass@example.com",
		} {
			if strings.Contains(got, secret) {
				t.Fatalf("notify.command inherited secret %q", secret)
			}
		}
	})

	t.Run("apprise with custom urls_env receives APPRISE_URLS and strips other secrets", func(t *testing.T) {
		clearDumps(t)
		cfg := baseCfg
		cfg.Notify.Via = "apprise"
		cfg.Notify.Steps = []config.NotifyStep{{Via: "apprise", UrlsEnv: "CUSTOM_APPRISE_URLS"}}
		res := Notify(context.Background(), cfg, Message{Title: "t", Body: "b", Type: "info"}, &strings.Builder{})
		if res.Outcome != "accepted" {
			t.Fatalf("apprise notify failed: %+v", res)
		}
		got := readDumps(t)
		if !strings.Contains(got, "APPRISE_URLS=mailto://user:pass@example.com") {
			t.Fatal("apprise did not receive APPRISE_URLS")
		}
		for _, forbidden := range []string{"CUSTOM_APPRISE_URLS=", "PO_TOKEN=", "PO_USER=", "SHOUTRRR_URLS=", "SLACK_APP_TOKEN=", "GH_WEBHOOK_SECRET="} {
			if strings.Contains(got, forbidden) {
				t.Fatalf("apprise inherited forbidden env %q", forbidden)
			}
		}
	})

	t.Run("apprise with urls_env APPRISE_URLS keeps APPRISE_URLS and strips other secrets", func(t *testing.T) {
		clearDumps(t)
		cfg := baseCfg
		cfg.Notify.Via = "apprise"
		cfg.Notify.Steps = []config.NotifyStep{{Via: "apprise", UrlsEnv: "APPRISE_URLS"}}
		res := Notify(context.Background(), cfg, Message{Title: "t", Body: "b", Type: "info"}, &strings.Builder{})
		if res.Outcome != "accepted" {
			t.Fatalf("apprise notify failed: %+v", res)
		}
		got := readDumps(t)
		if !strings.Contains(got, "APPRISE_URLS=mailto://direct:pass@example.com") {
			t.Fatal("apprise lost APPRISE_URLS when urls_env is APPRISE_URLS")
		}
		for _, forbidden := range []string{"CUSTOM_APPRISE_URLS=", "PO_TOKEN=", "PO_USER=", "SHOUTRRR_URLS=", "SLACK_APP_TOKEN=", "GH_WEBHOOK_SECRET="} {
			if strings.Contains(got, forbidden) {
				t.Fatalf("apprise inherited forbidden env %q", forbidden)
			}
		}

		// Doctor must also preserve APPRISE_URLS when probing that step.
		clearDumps(t)
		report := Doctor(context.Background(), cfg)
		if len(report) == 0 || report[0].Route != "apprise" || !report[0].Ready {
			t.Fatalf("doctor failed for apprise with urls_env=APPRISE_URLS: %+v", report)
		}
		got = readDumps(t)
		if !strings.Contains(got, "APPRISE_URLS=mailto://direct:pass@example.com") {
			t.Fatal("doctor apprise lost APPRISE_URLS")
		}
		for _, forbidden := range []string{"CUSTOM_APPRISE_URLS=", "PO_TOKEN=", "PO_USER=", "SHOUTRRR_URLS=", "SLACK_APP_TOKEN=", "GH_WEBHOOK_SECRET="} {
			if strings.Contains(got, forbidden) {
				t.Fatalf("doctor apprise inherited forbidden env %q", forbidden)
			}
		}
	})
}
