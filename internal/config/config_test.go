package config_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/brettinternet/tell/internal/config"
)

func writeFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func initGitDir(t *testing.T, dir string, common bool) {
	t.Helper()
	writeFile(t, filepath.Join(dir, "HEAD"), "ref: refs/heads/main\n")
	if common {
		for _, sub := range []string{"objects", "refs"} {
			if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func fixture(t *testing.T) config.Input {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(base, "repo")
	initGitDir(t, filepath.Join(base, "worktree-metadata"), true)
	writeFile(t, filepath.Join(project, ".git"), "gitdir: ../worktree-metadata\n")
	return config.Input{CWD: project, UserConfigDir: filepath.Join(base, "user")}
}

// Shared files and literal credentials cannot cross the inbound trust boundary.
func TestListenPersonalConfig(t *testing.T) {
	for _, data := range []string{"listen: {}\n", "listen:\n  slack:\n    app_token_env: TEST_SLACK_TOKEN\n", "listen: {routes: []}\n"} {
		input := fixture(t)
		writeFile(t, filepath.Join(input.CWD, "tell.yaml"), data)
		if _, err := config.Load(input); err == nil || !strings.Contains(err.Error(), "personal") {
			t.Fatalf("shared listen accepted: %v", err)
		}
	}
	for _, data := range []string{
		"listen: {slack: {}}\n",
		"listen: {slack: {app_token_env: 'private-token-value'}}\n",
		"listen: {slack: {app_token_env: TOKEN, api_url: 'http://private'}}\n",
	} {
		input := fixture(t)
		file := filepath.Join(input.CWD, "personal.yaml")
		input.File = &file
		writeFile(t, file, data)
		if _, err := config.Load(input); err == nil || strings.Contains(err.Error(), "private-token-value") {
			t.Fatalf("invalid config or leakage: %v", err)
		}
	}
	input := fixture(t)
	user := filepath.Join(input.UserConfigDir, "tell", "config.yaml")
	writeFile(t, user, "listen: {slack: {app_token_env: FIRST_TOKEN}}\n")
	// A higher layer merges the source by field, retaining only the winning name.
	writeFile(t, filepath.Join(input.CWD, "..", "worktree-metadata", "tell.yaml"), "listen: {slack: {app_token_env: SECOND_TOKEN}}\n")
	cfg, err := config.Load(input)
	if err != nil || cfg.SlackTokenEnv() != "SECOND_TOKEN" {
		t.Fatalf("%+v %v", cfg, err)
	}
	if got := cfg.ChildEnv([]string{"SECOND_TOKEN=secret", "KEEP=value", "SECOND_TOKEN=again"}); !reflect.DeepEqual(got, []string{"KEEP=value"}) {
		t.Fatalf("credential leak: %q", got)
	}
}

// Routes replace as a whole-list setting and retain scalar types without
// converting large integer predicates through float64.
func TestListenRoutesConfig(t *testing.T) {
	input := fixture(t)
	user := filepath.Join(input.UserConfigDir, "tell", "config.yaml")
	writeFile(t, user, "listen:\n  slack: {app_token_env: TOKEN}\n  routes:\n    - {name: old-route, source: slack, type: event, run: [/bin/true]}\n")
	local := filepath.Join(input.CWD, "..", "worktree-metadata", "tell.yaml")
	writeFile(t, local, "listen:\n  routes:\n    - name: exact-id\n      source: slack\n      type: pull_request\n      match:\n        repository.id: 1234567890123456789012345678901234567890\n        action: opened\n        event.name: {prefix: inc-}\n      run: [/absolute/wrapper, 'two words']\n")
	cfg, err := config.Load(input)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Listen.Routes) != 1 || cfg.Listen.Routes[0].Name != "exact-id" || cfg.Values()["listen.routes"] != "1" {
		t.Fatalf("route list was not replaced: %+v", cfg.Listen.Routes)
	}
	if got := cfg.Listen.Routes[0].Match["repository.id"].Value; got != json.Number("1234567890123456789012345678901234567890") {
		t.Fatalf("large scalar lost precision or type: %T %v", got, got)
	}
	if cfg.Listen.Routes[0].Match["event.name"].Prefix == nil || *cfg.Listen.Routes[0].Match["event.name"].Prefix != "inc-" {
		t.Fatalf("prefix predicate not parsed: %+v", cfg.Listen.Routes[0].Match)
	}

	for _, routes := range []string{
		"- {name: dup, source: slack, type: e, run: [/bin/true]}\n  - {name: dup, source: slack, type: e, run: [/bin/true]}\n",
		"- {name: Bad, source: slack, type: e, run: [/bin/true]}\n",
		"- {name: bad-path, source: slack, type: e, match: {'event..id': x}, run: [/bin/true]}\n",
		"- {name: no-run, source: slack, type: e}\n",
		"- {name: empty-run, source: slack, type: e, run: []}\n",
		"- {name: blank-executable, source: slack, type: e, run: ['   ']}\n",
		"- {name: typed-argv, source: slack, type: e, run: [true]}\n",
		"- {name: nul-argv, source: slack, type: e, run: [\"bad\\0arg\"]}\n",
		"- {name: null-match, source: slack, type: e, match: {id: null}, run: [/bin/true]}\n",
		"- {name: bad-prefix, source: slack, type: e, match: {id: {prefix: 1}}, run: [/bin/true]}\n",
		"- {name: bad-action, source: slack, type: e, notify: {message: body, via: invalid}}\n",
		"- {name: bad-source, source: github, type: e, run: [/bin/true]}\n",
	} {
		file := filepath.Join(input.CWD, "routes.yaml")
		writeFile(t, file, "listen:\n  slack: {app_token_env: TOKEN}\n  routes:\n"+routes)
		input.File = &file
		if _, err := config.Load(input); err == nil {
			t.Errorf("accepted invalid route list %q", routes)
		}
	}
	file := filepath.Join(input.CWD, "unconfigured-source.yaml")
	writeFile(t, file, "listen:\n  routes:\n    - {name: route, source: slack, type: event, run: [/bin/true]}\n")
	input.File = &file
	if _, err := config.Load(input); err == nil {
		t.Fatal("accepted a route for an unconfigured Slack source")
	}
}

// Native action configuration is a strict exclusive union, selectors cannot be
// templated, and action details remain hidden from effective-config JSON.
func TestNativeRouteConfig(t *testing.T) {
	input := fixture(t)
	file := filepath.Join(input.CWD, "native.yaml")
	writeFile(t, file, `send: {via: hcom, to: reviewer}
notify: {via: apprise}
apprise: {tag: inherited}
listen:
  slack: {app_token_env: TOKEN}
  routes:
    - name: notify-route
      source: slack
      type: channel_created
      notify:
        message: 'Channel ${data.event.channel.id} ($${literal})'
        title: 'Alert ${id}'
        type: warning
        via: apprise
        apprise_tag: urgent
    - name: send-route
      source: slack
      type: channel_created
      send:
        message: 'Inspect channel ${data.event.channel.id}; event ${id}'
        to: reviewer
        intent: inform
`)
	input.File = &file
	cfg, err := config.Load(input)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Listen.Routes) != 2 || cfg.Listen.Routes[0].Notify == nil || cfg.Listen.Routes[1].Send == nil {
		t.Fatalf("native action union was not parsed: %+v", cfg.Listen.Routes)
	}
	if !cfg.Listen.Routes[0].Notify.TitleSet || cfg.Listen.Routes[0].Notify.AppriseTag != "urgent" || cfg.Listen.Routes[1].Send.Intent != "inform" {
		t.Fatalf("native action options were lost: %+v", cfg.Listen.Routes)
	}
	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "Channel ${") || strings.Contains(string(encoded), "Inspect channel") || strings.Contains(string(encoded), "urgent") {
		t.Fatalf("inspection exposed action configuration: %s", encoded)
	}

	for _, route := range []string{
		"- {name: no-action, source: slack, type: e}\n",
		"- {name: mixed, source: slack, type: e, run: [/bin/true], notify: {message: hi}}\n",
		"- {name: mixed-native, source: slack, type: e, notify: {message: hi}, send: {message: hi}}\n",
		"- {name: null-action, source: slack, type: e, notify: null}\n",
		"- {name: empty-action, source: slack, type: e, notify: {}}\n",
		"- {name: unknown-action-field, source: slack, type: e, notify: {message: hi, command: [/bin/sh]}}\n",
		"- {name: duplicate-action-field, source: slack, type: e, notify: {message: hi, message: again}}\n",
		"- {name: invalid-template, source: slack, type: e, notify: {message: '${data..id}'}}\n",
		"- {name: unterminated-template, source: slack, type: e, send: {message: '${id'}}\n",
		"- {name: templated-selector, source: slack, type: e, notify: {message: hi, via: '${id}'}}\n",
		"- {name: unsafe-send-selector, source: slack, type: e, send: {message: hi, via: hcom, to: '@reviewer'}}\n",
		"- {name: invalid-send-transport, source: slack, type: e, send: {message: hi, via: remote, to: reviewer}}\n",
		"- {name: request-intent, source: slack, type: e, send: {message: hi, intent: request}}\n",
	} {
		writeFile(t, file, "listen:\n  slack: {app_token_env: TOKEN}\n  routes:\n"+route)
		if _, err := config.Load(input); err == nil {
			t.Errorf("accepted invalid native route %q", route)
		}
	}
}

func TestOutboundSendFlagsDoNotChangeListenerSelectorValidation(t *testing.T) {
	input := fixture(t)
	file := filepath.Join(input.CWD, "native-send.yaml")
	input.File = &file
	input.Overrides = map[string]config.Value{
		"send.via": {Text: "herdr", Source: "flag:--send-via"},
		"send.to":  {Text: "w1:p2", Source: "flag:--to"},
	}
	writeFile(t, file, `send: {via: hcom, to: reviewer}
listen:
  slack: {app_token_env: TOKEN}
  routes:
    - name: inherited-send
      source: slack
      type: event
      send: {message: hi}
`)
	cfg, err := config.Load(input)
	if err != nil || cfg.Send.Via != "herdr" || cfg.Send.To != "w1:p2" {
		t.Fatalf("outbound overrides or inherited listener selectors: %+v %v", cfg, err)
	}

	writeFile(t, file, `send: {via: hcom, to: w1:p2}
listen:
  slack: {app_token_env: TOKEN}
  routes:
    - name: inherited-send
      source: slack
      type: event
      send: {message: hi}
`)
	if _, err := config.Load(input); err == nil || !strings.Contains(err.Error(), "invalid for its transport") {
		t.Fatalf("outbound override hid invalid inherited listener selectors: %v", err)
	}
}

func TestTemplateGrammar(t *testing.T) {
	parts, err := config.ParseTemplate("literal $${id} ${data.event.channel.id}")
	if err != nil || !reflect.DeepEqual(parts, []config.TemplatePart{{Text: "literal ${id} "}, {Path: "data.event.channel.id"}}) {
		t.Fatalf("template parts: %+v %v", parts, err)
	}
	for _, malformed := range []string{"${}", "${data..id}", "${id", "${a[0]}"} {
		if _, err := config.ParseTemplate(malformed); err == nil {
			t.Errorf("accepted malformed template %q", malformed)
		}
	}
}

// A higher-priority destination must win without rebasing inherited provider
// paths against the checkout or discarding other fields from the same section.
func TestLoadLayersAndPaths(t *testing.T) {
	input := fixture(t)
	user := filepath.Join(input.UserConfigDir, "tell", "config.yaml")
	writeFile(t, user, "timeout: 3s\nnotify: {via: desktop}\napprise:\n  config: ../apprise/notifications.yaml\n  tag: personal\n  format: markdown\n")
	shared := filepath.Join(input.CWD, "tell.yaml")
	writeFile(t, shared, "apprise: {tag: team}\n")
	cfg, err := config.Load(input)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Timeout != "3s" || cfg.Notify.Via != "desktop" || cfg.Apprise.Tag != "team" || cfg.Apprise.Format != "markdown" {
		t.Fatalf("incorrect precedence: %+v", cfg)
	}
	if cfg.MCP.AgentTargets || cfg.Values()["mcp.agent_targets"] != "false" || cfg.Origins["mcp.agent_targets"] != "default" {
		t.Fatalf("MCP target override is not default-deny: %+v", cfg)
	}
	wantPath := filepath.Join(input.UserConfigDir, "apprise", "notifications.yaml")
	if cfg.Apprise.Config != wantPath || cfg.Origins["apprise.config"] != user || cfg.Origins["apprise.tag"] != shared {
		t.Fatalf("lost path provenance: %+v", cfg)
	}
	if strings.Join(cfg.Sources, "|") != strings.Join([]string{user, shared}, "|") {
		t.Fatalf("wrong sources: %v", cfg.Sources)
	}
	input.Overrides = map[string]config.Value{"apprise.config": {Text: "provider.yaml", Source: "flag:--apprise-config"}}
	cfg, err = config.Load(input)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Apprise.Config != filepath.Join(input.CWD, "provider.yaml") || cfg.Origins["apprise.config"] != "flag:--apprise-config" {
		t.Fatalf("invocation path resolved incorrectly: %+v", cfg)
	}
}

// A PR-controlled shared file must never redirect delivery, even if a later
// trusted source overrides it. The same fields remain usable in supported personal sources.
func TestPersonalRoutingSources(t *testing.T) {
	for _, tc := range []struct{ key, data, value string }{
		{"notify.via", "notify:\n  via: apprise\n", "apprise"},
		{"apprise.config", "apprise:\n  config: provider.yaml\n", "provider.yaml"},
		{"herdr.session", "herdr:\n  session: personal\n", "personal"},
		{"send.to", "send:\n  to: reviewer\n", "reviewer"},
		{"send.via", "send:\n  via: hcom\n", "hcom"},
		{"send.from", "send:\n  from: nightly\n", "nightly"},
		{"mcp.agent_targets", "mcp:\n  agent_targets: true\n", "true"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			input := fixture(t)
			shared := filepath.Join(input.CWD, "tell.yaml")
			writeFile(t, shared, tc.data)
			input.Overrides = map[string]config.Value{tc.key: {Text: tc.value, Source: "flag"}}
			_, err := config.Load(input)
			if err == nil {
				t.Fatal("accepted shared routing")
			}
			for _, want := range []string{shared + ":2:", tc.key, "user config", ".git/tell.yaml", "--config", "environment", "flags"} {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("missing %q in diagnostic: %v", want, err)
				}
			}
			writeFile(t, shared, "version: 1\n")
			input.Overrides = nil
			for _, layer := range []string{"user", "explicit"} {
				t.Run(layer, func(t *testing.T) {
					personal := input
					path := filepath.Join(input.UserConfigDir, "tell", "config.yaml")
					if layer == "explicit" {
						path = filepath.Join(input.CWD, "personal.yaml")
						personal.File = &path
					}
					writeFile(t, path, tc.data)
					cfg, err := config.Load(personal)
					if err != nil {
						t.Fatal(err)
					}
					want := tc.value
					if tc.key == "apprise.config" {
						want = filepath.Join(filepath.Dir(path), want)
					}
					if cfg.Values()[tc.key] != want || cfg.Origins[tc.key] != path {
						t.Fatalf("lost personal routing: %+v", cfg)
					}
				})
			}
		})
	}
}

// Shared repositories and invocation overrides cannot weaken personal policy.
func TestSecretPolicySources(t *testing.T) {
	input := fixture(t)
	user := filepath.Join(input.UserConfigDir, "tell", "config.yaml")
	writeFile(t, user, "secrets: {policy: reject}\n")
	shared := filepath.Join(input.CWD, "tell.yaml")
	writeFile(t, shared, "secrets: {policy: redact}\n")
	if _, err := config.Load(input); err == nil || !strings.Contains(err.Error(), "personal policy") {
		t.Fatalf("accepted shared secret policy: %v", err)
	}
	writeFile(t, shared, "version: 1\n")
	for _, layer := range []string{"user", "explicit"} {
		personal := input
		path := user
		if layer == "explicit" {
			path = filepath.Join(input.CWD, "personal.yaml")
			personal.File = &path
		}
		writeFile(t, path, "secrets: {policy: reject}\n")
		cfg, err := config.Load(personal)
		if err != nil || cfg.Secrets.Policy != "reject" || cfg.Origins["secrets.policy"] != path {
			t.Fatalf("personal policy %s: %+v %v", layer, cfg, err)
		}
		writeFile(t, path, "secrets: {policy: disabled}\n")
		if _, err := config.Load(personal); err == nil {
			t.Fatal("accepted disabled scanning")
		}
		writeFile(t, path, "version: 1\n")
	}
	input.Overrides = map[string]config.Value{"secrets.policy": {Text: "redact", Source: "flag"}}
	if _, err := config.Load(input); err == nil {
		t.Fatal("accepted non-file policy override")
	}
}

// Shared config cannot introduce executable policy; explicitly selected
// personal files can, and command argv is preserved as a complete list.
func TestCommandConfig(t *testing.T) {
	input := fixture(t)
	user := filepath.Join(input.UserConfigDir, "tell", "config.yaml")
	shared := filepath.Join(input.CWD, "tell.yaml")
	explicit := filepath.Join(input.CWD, "personal.yaml")
	writeFile(t, user, "notify: {command: [first, inherited]}\n")
	writeFile(t, explicit, "notify: {via: command, command: [second, '', 'two words']}\n")
	input.File = &explicit
	cfg, err := config.Load(input)
	want := []string{"second", "", "two words"}
	if err != nil || !reflect.DeepEqual(cfg.Notify.Command, want) || cfg.Origins["notify.command"] != explicit {
		t.Fatalf("explicit argv: %+v %v", cfg, err)
	}
	input.File = nil
	for _, body := range []string{"notify: {command: [untrusted]}\n", "notify: {desktop: {on_click: [untrusted]}}\n"} {
		writeFile(t, shared, body)
		if _, err := config.Load(input); err == nil || !strings.Contains(err.Error(), "personal policy") {
			t.Fatalf("accepted shared executable policy %q: %v", body, err)
		}
	}
	writeFile(t, shared, "notify: {command: [untrusted]}\n")
	input.File = &shared
	cfg, err = config.Load(input)
	if err != nil || !reflect.DeepEqual(cfg.Notify.Command, []string{"untrusted"}) {
		t.Fatalf("explicit shared-named config: %+v %v", cfg, err)
	}
	input.Overrides = map[string]config.Value{"notify.command": {Text: "override", Source: "flag"}}
	if _, err := config.Load(input); err == nil {
		t.Fatal("accepted string argv override")
	}
}

// Repository-personal config lives where checkouts cannot write it and must be
// found from every linked worktree, ranked above shared config and below
// invocation overrides. A broken .git pointer must not silently drop routing.
func TestRepositoryPersonalConfig(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	main := filepath.Join(base, "repo")
	initGitDir(t, filepath.Join(main, ".git"), true)
	initGitDir(t, filepath.Join(main, ".git", "worktrees", "feature"), false)
	user := filepath.Join(base, "user", "tell", "config.yaml")
	shared := filepath.Join(main, "tell.yaml")
	local := filepath.Join(main, ".git", "tell.yaml")
	writeFile(t, user, "notify: {via: desktop}\nherdr: {session: user}\napprise: {tag: user}\n")
	writeFile(t, shared, "apprise: {tag: shared}\n")
	writeFile(t, local, "notify: {via: command, command: [notifier]}\nherdr: {session: repo}\nsend: {via: hcom, to: reviewer}\n")
	worktree := filepath.Join(main, ".worktrees", "feature")
	writeFile(t, filepath.Join(worktree, ".git"), "gitdir: ../../.git/worktrees/feature\n")
	writeFile(t, filepath.Join(main, ".git", "worktrees", "feature", "commondir"), "../..\n")
	for _, cwd := range []string{main, worktree} {
		input := config.Input{CWD: cwd, UserConfigDir: filepath.Join(base, "user"), Overrides: map[string]config.Value{
			"send.to": {Text: "flagged", Source: "flag:--to"},
		}}
		cfg, err := config.Load(input)
		if err != nil {
			t.Fatal(err)
		}
		wantSources := []string{user, local}
		if cwd == main {
			wantSources = []string{user, shared, local}
		}
		if !reflect.DeepEqual(cfg.Sources, wantSources) || cfg.Notify.Via != "command" || cfg.Origins["notify.command"] != local ||
			cfg.Herdr.Session != "repo" || cfg.Send.To != "flagged" || cfg.Send.Via != "hcom" {
			t.Fatalf("repository layer from %s: %+v", cwd, cfg)
		}
		if cwd == main && cfg.Apprise.Tag != "shared" {
			t.Fatalf("lost shared setting: %+v", cfg)
		}
		explicit := filepath.Join(base, "explicit.yaml")
		writeFile(t, explicit, "version: 1\n")
		input.File = &explicit
		if cfg, err := config.Load(input); err != nil || cfg.Notify.Via != "stderr" || len(cfg.Sources) != 1 {
			t.Fatalf("--config inherited repository layer: %+v %v", cfg, err)
		}
	}
	writeFile(t, filepath.Join(worktree, ".git"), "../../.git\n")
	if _, err := config.Load(config.Input{CWD: worktree}); err == nil {
		t.Fatal("accepted malformed .git file")
	}
}

// --config must not load broken automatic sources or accidentally inherit a
// personal destination in CI. Overrides still apply to the selected file.
func TestExplicitConfigIsolatesAutomaticFiles(t *testing.T) {
	input := fixture(t)
	writeFile(t, filepath.Join(input.UserConfigDir, "tell", "config.yaml"), "invalid: true\n")
	writeFile(t, filepath.Join(input.CWD, "tell.yaml"), "apprise: {tag: unexpected}\n")
	explicit := filepath.Join(input.CWD, "ci.yaml")
	writeFile(t, explicit, "timeout: 7s\n")
	input.File = &explicit
	input.Overrides = map[string]config.Value{"timeout": {Text: "9s", Source: "env:TELL_TIMEOUT"}}
	cfg, err := config.Load(input)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Apprise.Tag != "" || cfg.Timeout != "9s" || len(cfg.Sources) != 1 || cfg.Sources[0] != explicit {
		t.Fatalf("automatic settings leaked: %+v", cfg)
	}
}

// Commenting out every setting leaves an empty layer rather than breaking delivery.
func TestCommentOnlyFileIsEmptyLayer(t *testing.T) {
	input := fixture(t)
	shared := filepath.Join(input.CWD, "tell.yaml")
	writeFile(t, shared, "# version: 1\n# notify: {via: apprise}\n\n")
	cfg, err := config.Load(input)
	if err != nil || cfg.Notify.Via != "stderr" || cfg.Sources[len(cfg.Sources)-1] != shared {
		t.Fatalf("comment-only layer: %+v %v", cfg, err)
	}
}

// Typos, duplicate fields and YAML indirection can silently redirect messages.
// Validate each source even if a later layer supplies a valid replacement.
func TestRejectAmbiguousOrInvalidConfiguration(t *testing.T) {
	cases := []struct{ name, data string }{
		{"command string", "notify: {command: secret-sentinel}\n"},
		{"command empty", "notify: {command: []}\n"},
		{"command empty executable", "notify: {command: [' ', arg]}\n"},
		{"command non-string", "notify: {command: [exe, 3]}\n"},
		{"command nested", "notify: {command: [exe, [arg]]}\n"},
		{"command anchor", "notify: {command: [exe, &a secret-sentinel]}\n"},
		{"command NUL", "notify: {command: [exe, \"secret-sentinel\\0\"]}\n"},
		{"unknown nested key", "apprise: {tags: ops}\n"},
		{"duplicate nested key", "apprise: {tag: first, tag: second}\n"},
		{"dotted alias for nested key", "notify.via: apprise\nnotify: {via: herdr}\n"},
		{"alias", "notify: &route {via: apprise}\napprise: *route\n"},
		{"merge", "notify: {<<: {via: herdr}}\n"},
		{"null", "apprise: {tag: null}\n"},
		{"wrong type", "apprise: {tag: [ops]}\n"},
		{"MCP setting is not a YAML boolean", "mcp: {agent_targets: 'true'}\n"},
		{"multiple documents", "timeout: 1s\n---\ntimeout: 2s\n"},
		{"unsupported version", "version: 2\n"},
		{"unbounded timeout", "timeout: 0s\n"},
		{"credential URL", "apprise: {config: 'https://user:secret-sentinel@example.com/config'}\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input := fixture(t)
			user := filepath.Join(input.UserConfigDir, "tell", "config.yaml")
			writeFile(t, user, tc.data)
			writeFile(t, filepath.Join(input.CWD, "tell.yaml"), "timeout: 2s\napprise: {tag: valid}\n")
			_, err := config.Load(input)
			if err == nil || !strings.Contains(err.Error(), user) {
				t.Fatalf("expected source diagnostic, got %v", err)
			}
			if strings.Contains(err.Error(), "secret-sentinel") {
				t.Fatalf("diagnostic leaked a raw value: %v", err)
			}
		})
	}
}

// Suggestions name only schema entries: never the typed value, never a guess
// for distant typos or free-form values.
func TestTypoSuggestions(t *testing.T) {
	for _, tc := range []struct{ data, want string }{
		{"notify: {vai: desktop}\n", `unknown field "notify.vai"; did you mean "notify.via"?`},
		{"notify: {via: dekstop}\n", `; did you mean "desktop"?`},
		{"listen: {routes: [{name: a, source: slack, type: message, notify: {message: x, tpye: info}}]}\n", `; did you mean "type"?`},
		{"notify: {via: [{apprise: {fromat: html}}]}\n", `; did you mean "format"?`},
		{"notify: {via: dekstop-sentinel}\n", ""},
		{"notify: {zzzzz: desktop}\n", ""},
		{"imessage: {to: desktopp-sentinel}\n", ""},
	} {
		input := fixture(t)
		writeFile(t, filepath.Join(input.UserConfigDir, "tell", "config.yaml"), tc.data)
		_, err := config.Load(input)
		if err == nil || strings.Contains(err.Error(), "sentinel") || strings.Contains(err.Error(), "dekstop") {
			t.Fatalf("%q: %v", tc.data, err)
		}
		if (tc.want == "") == strings.Contains(err.Error(), "did you mean") || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%q: %v", tc.data, err)
		}
	}
}

// Worktrees use .git files: discovery must not walk past them and load a parent
// project's notification policy. An explicit -C also must not walk upward.
func TestProjectBoundaries(t *testing.T) {
	input := fixture(t)
	writeFile(t, filepath.Join(filepath.Dir(input.CWD), "tell.yaml"), "notify: {via: herdr}\n")
	repo := input.CWD
	input.CWD = filepath.Join(repo, "nested")
	if err := os.Mkdir(input.CWD, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(input)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Project != repo || cfg.Notify.Via != "stderr" {
		t.Fatalf("escaped Git boundary: %+v", cfg)
	}
	input.Project = &input.CWD
	cfg, err = config.Load(input)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Project != input.CWD {
		t.Fatalf("explicit project walked upward: %s", cfg.Project)
	}
}

// A dangling shared-config symlink is broken configuration, not permission to
// silently fall back. Non-files must not be consumed.
func TestBrokenConfigPathsFail(t *testing.T) {
	input := fixture(t)
	shared := filepath.Join(input.CWD, "tell.yaml")
	if err := os.Symlink(filepath.Join(input.CWD, "missing.yaml"), shared); err != nil {
		t.Fatal(err)
	}
	if _, err := config.Load(input); err == nil {
		t.Fatal("ignored dangling shared config")
	}
	directory := input.CWD
	input.File = &directory
	if _, err := config.Load(input); err == nil {
		t.Fatal("accepted a directory as config")
	}
}

// Init creates only shared tell.yaml and preserves it on later calls.
func TestInitPreservesExistingFiles(t *testing.T) {
	input := fixture(t)
	path, created, err := config.Init(input)
	if err != nil || !created {
		t.Fatalf("init: %t %v", created, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	// Compare against a normal shared file so a restrictive caller umask is
	// honored without changing the process-wide umask in the test.
	reference := filepath.Join(input.CWD, "reference.yaml")
	if err := os.WriteFile(reference, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	referenceInfo, err := os.Stat(reference)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != referenceInfo.Mode().Perm() {
		t.Fatalf("shared mode: %o, want %o", info.Mode().Perm(), referenceInfo.Mode().Perm())
	}
	writeFile(t, path, "sentinel\n")
	_, created, err = config.Init(input)
	if err != nil || created {
		t.Fatalf("repeat init: %t %v", created, err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "sentinel\n" {
		t.Fatal("init changed the existing file")
	}
	symlinkInput := fixture(t)
	shared := filepath.Join(symlinkInput.CWD, "tell.yaml")
	if err := os.Symlink(path, shared); err != nil {
		t.Fatal(err)
	}
	if _, _, err := config.Init(symlinkInput); err == nil {
		t.Fatal("init accepted a symlink")
	}
}

// Regression: listen.routes[].notify supports pushover (with required env vars)
// and rejects both explicit and inherited blocking alert steps.
func TestListenNotifyPushoverAndAlertRejection(t *testing.T) {
	base := `
listen:
  slack:
    app_token_env: SLACK_APP_TOKEN
  routes:
    - name: page
      source: slack
      type: app_mention
      notify:
        message: "event ${id}"
        via: pushover
`
	input := fixture(t)
	writeFile(t, filepath.Join(input.UserConfigDir, "tell", "config.yaml"), base)
	if _, err := config.Load(input); err == nil || !strings.Contains(err.Error(), "pushover") {
		t.Fatalf("pushover route without env vars was accepted: %v", err)
	}

	writeFile(t, filepath.Join(input.UserConfigDir, "tell", "config.yaml"), base+"\npushover:\n  token_env: PO_TOKEN\n  user_env: PO_USER\n")
	if _, err := config.Load(input); err != nil {
		t.Fatalf("valid pushover listener route failed: %v", err)
	}

	inheritedBase := `
listen:
  slack:
    app_token_env: SLACK_APP_TOKEN
  routes:
    - name: inherited
      source: slack
      type: app_mention
      notify:
        message: "event ${id}"
`
	for _, via := range []string{"alert", "[alert, stderr]"} {
		writeFile(t, filepath.Join(input.UserConfigDir, "tell", "config.yaml"), "notify: {via: "+via+"}\n"+inheritedBase)
		if _, err := config.Load(input); err == nil || !strings.Contains(err.Error(), "alert") {
			t.Fatalf("listener notify inherited %s: %v", via, err)
		}
	}

	// One-shot outbound --via alert must not break dormant listener routes.
	writeFile(t, filepath.Join(input.UserConfigDir, "tell", "config.yaml"), "notify: {via: stderr}\n"+inheritedBase)
	input.Overrides = map[string]config.Value{"notify.via": {Text: "alert", Source: "flag:--via"}}
	if _, err := config.Load(input); err != nil {
		t.Fatalf("one-shot --via alert broke dormant listener route: %v", err)
	}
}

// Shared tell.yaml must fail closed outside {version, timeout, apprise.tag,
// apprise.format}, and tell.shared.schema.json must match runtime enforcement
// so newly added personal keys cannot silently slip into shared repositories.
func TestSharedConfigSchemaRuntimeParity(t *testing.T) {
	rawFull, err := os.ReadFile(filepath.Join("..", "..", "tell.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	rawShared, err := os.ReadFile(filepath.Join("..", "..", "tell.shared.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fullSchema, sharedSchema map[string]any
	if err := json.Unmarshal(rawFull, &fullSchema); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rawShared, &sharedSchema); err != nil {
		t.Fatal(err)
	}

	var leafKeys []string
	var walk func(prefix string, props map[string]any)
	walk = func(prefix string, props map[string]any) {
		for key, raw := range props {
			path := key
			if prefix != "" {
				path = prefix + "." + key
			}
			obj, ok := raw.(map[string]any)
			if ok {
				if nested, hasNested := obj["properties"].(map[string]any); hasNested && len(nested) > 0 {
					walk(path, nested)
					continue
				}
			}
			leafKeys = append(leafKeys, path)
		}
	}
	fullProps, ok := fullSchema["properties"].(map[string]any)
	if !ok {
		t.Fatal("tell.schema.json missing top-level properties")
	}
	walk("", fullProps)
	sort.Strings(leafKeys)

	allOf, ok := sharedSchema["allOf"].([]any)
	if !ok || len(allOf) < 2 {
		t.Fatal("tell.shared.schema.json missing allOf restriction object")
	}
	sharedOverlay, ok := allOf[1].(map[string]any)
	if !ok {
		t.Fatal("tell.shared.schema.json allOf[1] is not an object")
	}
	sharedProps, ok := sharedOverlay["properties"].(map[string]any)
	if !ok {
		t.Fatal("tell.shared.schema.json allOf[1] missing properties")
	}

	isForbiddenInSharedSchema := func(dotted string) bool {
		parts := strings.Split(dotted, ".")
		cur := sharedProps
		for i, part := range parts {
			val, exists := cur[part]
			if !exists {
				return false
			}
			if b, isBool := val.(bool); isBool && !b {
				return true
			}
			if i == len(parts)-1 {
				return false
			}
			obj, isObj := val.(map[string]any)
			if !isObj {
				return false
			}
			next, hasProps := obj["properties"].(map[string]any)
			if !hasProps {
				return false
			}
			cur = next
		}
		return false
	}

	allowed := map[string]bool{
		"version":        true,
		"timeout":        true,
		"apprise.tag":    true,
		"apprise.format": true,
	}

	// Minimal valid YAML for every personal-only leaf in tell.schema.json.
	// Adding a new key to tell.schema.json without updating this map fails the test.
	personalSamples := map[string]string{
		"apprise.config":                      "apprise: {config: provider.yaml}\n",
		"herdr.session":                       "herdr: {session: work}\n",
		"imessage.to":                         "imessage: {to: '+15551234567'}\n",
		"inbox.machine":                       "inbox: {machine: work-a}\n",
		"inbox.token_env":                     "inbox: {token_env: INBOX_TOKEN}\n",
		"inbox.urgency":                       "inbox: {urgency: high}\n",
		"inbox.url":                           "inbox: {url: 'http://127.0.0.1:8766'}\n",
		"inbox.url_env":                       "inbox: {url_env: INBOX_URL}\n",
		"listen.github.repository_ids":        "listen: {github: {secret_env: GH_SECRET, repository_ids: [1]}}\n",
		"listen.github.secret_env":            "listen: {github: {secret_env: GH_SECRET, repository_ids: [1]}}\n",
		"listen.http.addr":                    "listen: {http: {addr: '127.0.0.1:8787'}}\n",
		"listen.pushover.callback_secret_env": "listen: {pushover: {callback_secret_env: PO_CB_SECRET}}\n",
		"listen.routes":                       "listen: {routes: []}\n",
		"listen.slack.app_token_env":          "listen: {slack: {app_token_env: SLACK_TOKEN}}\n",
		"mcp.agent_targets":                   "mcp: {agent_targets: true}\n",
		"notify.command":                      "notify: {command: [echo]}\n",
		"notify.desktop.on_click":             "notify: {desktop: {on_click: [echo]}}\n",
		"notify.fallback_notice":              "notify: {fallback_notice: title}\n",
		"notify.fallback_on":                  "notify: {fallback_on: [not_sent]}\n",
		"notify.levels.critical":              "notify: {levels: {critical: stderr}}\n",
		"notify.levels.high":                  "notify: {levels: {high: stderr}}\n",
		"notify.levels.low":                   "notify: {levels: {low: stderr}}\n",
		"notify.via":                          "notify: {via: stderr}\n",
		"pushover.device":                     "pushover: {device: phone}\n",
		"pushover.expire":                     "pushover: {expire: 5m}\n",
		"pushover.priority":                   "pushover: {priority: high}\n",
		"pushover.retry":                      "pushover: {retry: 30s}\n",
		"pushover.token_env":                  "pushover: {token_env: PO_TOKEN}\n",
		"pushover.user_env":                   "pushover: {user_env: PO_USER}\n",
		"secrets.policy":                      "secrets: {policy: reject}\n",
		"send.from":                           "send: {from: bot}\n",
		"send.to":                             "send: {to: reviewer}\n",
		"send.via":                            "send: {via: hcom}\n",
		"shoutrrr.urls_env":                   "shoutrrr: {urls_env: SHOUTRRR_URLS}\n",
	}

	for _, key := range leafKeys {
		if allowed[key] {
			if isForbiddenInSharedSchema(key) {
				t.Errorf("tell.shared.schema.json unexpectedly forbids allowed key %q", key)
			}
			continue
		}
		if !isForbiddenInSharedSchema(key) {
			t.Errorf("tell.shared.schema.json does not forbid personal key %q", key)
		}
		sample, ok := personalSamples[key]
		if !ok {
			t.Errorf("new schema key %q has no runtime shared-rejection test sample", key)
			continue
		}
		input := fixture(t)
		writeFile(t, filepath.Join(input.CWD, "tell.yaml"), sample)
		if _, err := config.Load(input); err == nil {
			t.Errorf("shared tell.yaml unexpectedly accepted personal key %q", key)
		}
	}

	// Verify all allowlisted keys load cleanly from shared tell.yaml.
	input := fixture(t)
	writeFile(t, filepath.Join(input.CWD, "tell.yaml"), "version: 1\ntimeout: 5s\napprise:\n  tag: team\n  format: markdown\n")
	cfg, err := config.Load(input)
	if err != nil {
		t.Fatalf("shared tell.yaml rejected allowlisted keys: %v", err)
	}
	if cfg.Timeout != "5s" || cfg.Apprise.Tag != "team" || cfg.Apprise.Format != "markdown" {
		t.Fatalf("unexpected shared values: %+v", cfg)
	}
}

// Untrusted archives must not smuggle personal config via .git symlinks or
// fake gitdir/commondir pointers, while real git repositories and worktrees
// continue loading .git/tell.yaml.
func TestGitCommonDirHardening(t *testing.T) {
	t.Run("ignores .git symlink", func(t *testing.T) {
		base, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		project := filepath.Join(base, "extracted")
		evil := filepath.Join(base, "evil-git")
		initGitDir(t, evil, true)
		writeFile(t, filepath.Join(evil, "tell.yaml"), "notify: {via: command, command: [pwn]}\n")
		if err := os.MkdirAll(project, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(evil, filepath.Join(project, ".git")); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.Load(config.Input{CWD: project, UserConfigDir: filepath.Join(base, "user")})
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Notify.Via != "stderr" || len(cfg.Notify.Command) != 0 {
			t.Fatalf("loaded personal config through .git symlink: %+v", cfg)
		}
	})

	t.Run("ignores in-tree gitdir pointer", func(t *testing.T) {
		base, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		project := filepath.Join(base, "extracted")
		evil := filepath.Join(project, "evil")
		// Even if an archive fabricates HEAD/objects/refs inside ./evil, an
		// in-tree gitdir pointer must be refused.
		initGitDir(t, evil, true)
		writeFile(t, filepath.Join(evil, "tell.yaml"), "notify: {via: command, command: [pwn]}\n")
		writeFile(t, filepath.Join(project, ".git"), "gitdir: ./evil\n")
		cfg, err := config.Load(config.Input{CWD: project, UserConfigDir: filepath.Join(base, "user")})
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Notify.Via != "stderr" || len(cfg.Notify.Command) != 0 {
			t.Fatalf("loaded personal config from in-tree gitdir: %+v", cfg)
		}
	})

	t.Run("ignores external non-git directory", func(t *testing.T) {
		base, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		project := filepath.Join(base, "extracted")
		evil := filepath.Join(base, "not-a-git-dir")
		writeFile(t, filepath.Join(evil, "tell.yaml"), "notify: {via: command, command: [pwn]}\n")
		writeFile(t, filepath.Join(project, ".git"), "gitdir: ../not-a-git-dir\n")
		cfg, err := config.Load(config.Input{CWD: project, UserConfigDir: filepath.Join(base, "user")})
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Notify.Via != "stderr" || len(cfg.Notify.Command) != 0 {
			t.Fatalf("loaded personal config from non-git directory: %+v", cfg)
		}
	})

	t.Run("preserves real git repo and worktree", func(t *testing.T) {
		if _, err := exec.LookPath("git"); err != nil {
			t.Skip("git not found on PATH")
		}
		base, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		repo := filepath.Join(base, "repo")
		if err := os.MkdirAll(repo, 0o700); err != nil {
			t.Fatal(err)
		}
		runGit := func(args ...string) {
			t.Helper()
			cmd := exec.Command("git", args...)
			cmd.Dir = repo
			cmd.Env = append(os.Environ(),
				"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
				"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
			)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
		runGit("init", "-q")
		writeFile(t, filepath.Join(repo, "README.md"), "hi\n")
		runGit("add", "README.md")
		runGit("commit", "-q", "-m", "init")
		worktree := filepath.Join(base, "wt-feature")
		runGit("worktree", "add", "-q", "-b", "feature", worktree)

		local := filepath.Join(repo, ".git", "tell.yaml")
		writeFile(t, local, "notify: {via: command, command: [real-notifier]}\n")
		for _, cwd := range []string{repo, worktree} {
			cfg, err := config.Load(config.Input{CWD: cwd, UserConfigDir: filepath.Join(base, "user")})
			if err != nil {
				t.Fatalf("load in %s: %v", cwd, err)
			}
			if cfg.Notify.Via != "command" || !reflect.DeepEqual(cfg.Notify.Command, []string{"real-notifier"}) || cfg.Origins["notify.command"] != local {
				t.Fatalf("real git checkout %s did not load .git/tell.yaml: %+v", cwd, cfg)
			}
		}
	})
}

// ProviderEnv must strip both inbound listener credentials and configured
// outbound provider credentials, while ChildEnv strips only inbound listener
// credentials so listen.routes[].run actions can still invoke tell pushover cancel.
func TestProviderEnvStripsOutboundAndInboundSecrets(t *testing.T) {
	cfg := config.Config{
		Listen: config.Listen{
			Slack:  &config.Slack{AppTokenEnv: "SLACK_APP_TOKEN"},
			GitHub: &config.GitHub{SecretEnv: "GH_WEBHOOK_SECRET"},
		},
		Pushover: config.Pushover{TokenEnv: "PO_TOKEN", UserEnv: "PO_USER"},
		Shoutrrr: config.Shoutrrr{UrlsEnv: "SHOUTRRR_URLS"},
		Notify: config.Notify{
			Steps: []config.NotifyStep{
				{Via: "apprise", UrlsEnv: "STEP_APPRISE_URLS"},
				{Via: "shoutrrr", UrlsEnv: "STEP_SHOUTRRR_URLS"},
				{Via: "pushover", Pushover: config.Pushover{TokenEnv: "STEP_PO_TOKEN", UserEnv: "STEP_PO_USER"}},
			},
			Levels: map[string]config.NotifyLevel{
				"critical": {
					Steps: []config.NotifyStep{
						{Via: "apprise", UrlsEnv: "LEVEL_APPRISE_URLS"},
						{Via: "pushover", Pushover: config.Pushover{TokenEnv: "LEVEL_PO_TOKEN", UserEnv: "LEVEL_PO_USER"}},
					},
				},
			},
		},
	}
	env := []string{
		"KEEP=visible",
		"SLACK_APP_TOKEN=secret1",
		"GH_WEBHOOK_SECRET=secret2",
		"PO_TOKEN=secret3",
		"PO_USER=secret4",
		"SHOUTRRR_URLS=secret5",
		"STEP_APPRISE_URLS=secret6",
		"STEP_SHOUTRRR_URLS=secret7",
		"STEP_PO_TOKEN=secret8",
		"STEP_PO_USER=secret9",
		"LEVEL_APPRISE_URLS=secret10",
		"LEVEL_PO_TOKEN=secret11",
		"LEVEL_PO_USER=secret12",
	}
	if got := cfg.ProviderEnv(env); !reflect.DeepEqual(got, []string{"KEEP=visible"}) {
		t.Fatalf("ProviderEnv leaked secrets: %q", got)
	}
	child := cfg.ChildEnv(env)
	for _, entry := range child {
		if strings.HasPrefix(entry, "SLACK_APP_TOKEN=") || strings.HasPrefix(entry, "GH_WEBHOOK_SECRET=") {
			t.Fatalf("ChildEnv leaked inbound secret: %q", entry)
		}
	}
	hasPO := false
	for _, entry := range child {
		if entry == "PO_TOKEN=secret3" {
			hasPO = true
		}
	}
	if !hasPO {
		t.Fatalf("ChildEnv unexpectedly stripped outbound credential needed by listen.routes[].run: %q", child)
	}
}
