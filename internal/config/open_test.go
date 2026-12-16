package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenConfigLoadAndValidation(t *testing.T) {
	dir := t.TempDir()
	userCfg := filepath.Join(dir, "tell", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(userCfg), 0o700); err != nil {
		t.Fatal(err)
	}
	content := `version: 1
open:
  default_browser: /Applications/Chromium.app
  default_user_data_dir: /Users/example/Library/Application Support/Chromium
  default_profile: Default
  slack_teams:
    acme: T0123456789
  herdr:
    app: com.mitchellh.ghostty
    focus_host: inbox.example.com
    session: default
    machines:
      - dev-a
      - dev-b
  rules:
    - match:
        hosts: ["github.com"]
        path_prefixes: ["/acme"]
      user_data_dir: /Users/example/Library/Application Support/Chromium-Profiles/work-a
    - match:
        hosts: ["*.acme.example"]
      browser: /Applications/Chromium.app
      profile: Profile 1
`
	if err := os.WriteFile(userCfg, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(dir, "repo")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(Input{CWD: project, UserConfigDir: dir})
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.Open.DefaultBrowser != "/Applications/Chromium.app" {
		t.Fatalf("unexpected default_browser: %q", cfg.Open.DefaultBrowser)
	}
	if cfg.Open.SlackTeams["acme"] != "T0123456789" {
		t.Fatalf("unexpected slack_teams: %#v", cfg.Open.SlackTeams)
	}
	if cfg.Open.Herdr.FocusHost != "inbox.example.com" || len(cfg.Open.Herdr.Machines) != 2 {
		t.Fatalf("unexpected open.herdr: %#v", cfg.Open.Herdr)
	}
	if len(cfg.Open.Rules) != 2 {
		t.Fatalf("expected 2 open rules, got %d", len(cfg.Open.Rules))
	}
}

func TestOpenConfigRejectsSharedAndUnsafeValues(t *testing.T) {
	t.Run("shared tell.yaml rejects open block", func(t *testing.T) {
		dir := t.TempDir()
		project := filepath.Join(dir, "repo")
		if err := os.MkdirAll(project, 0o700); err != nil {
			t.Fatal(err)
		}
		shared := "version: 1\nopen:\n  default_browser: /Applications/Safari.app\n"
		if err := os.WriteFile(filepath.Join(project, "tell.yaml"), []byte(shared), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Load(Input{CWD: project, UserConfigDir: dir})
		if err == nil || !strings.Contains(err.Error(), "open is personal configuration") {
			t.Fatalf("expected shared open rejection, got %v", err)
		}
	})

	cases := []struct {
		name string
		yaml string
		want string
	}{
		{
			name: "self-referential default_browser",
			yaml: "version: 1\nopen:\n  default_browser: /Users/example/Applications/Tell.app\n",
			want: "must not target Tell",
		},
		{
			name: "leading dash profile",
			yaml: "version: 1\nopen:\n  default_profile: --evil\n",
			want: "must not start with '-'",
		},
		{
			name: "invalid slack team id",
			yaml: "version: 1\nopen:\n  slack_teams:\n    acme: NOT_A_TEAM\n",
			want: "Slack team or enterprise ID",
		},
		{
			name: "invalid focus_host with scheme",
			yaml: "version: 1\nopen:\n  herdr:\n    focus_host: https://inbox.example.com\n",
			want: "bare hostname",
		},
		{
			name: "rule path_prefix without leading slash",
			yaml: "version: 1\nopen:\n  rules:\n    - match:\n        hosts: [github.com]\n        path_prefixes: [acme]\n      profile: Profile 1\n",
			want: "must start with '/'",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cfgPath := filepath.Join(dir, "tell.yaml")
			if err := os.WriteFile(cfgPath, []byte(tc.yaml), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := Load(Input{CWD: dir, File: &cfgPath})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got %v", tc.want, err)
			}
		})
	}
}
