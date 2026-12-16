package config_test

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/brettinternet/tell/internal/config"
)

// Ordered notify steps replace as a unit, step settings beat file defaults,
// and invocation selectors then override every step of that provider.
func TestNotifyCascadeConfigAndPrecedence(t *testing.T) {
	input := fixture(t)
	user := filepath.Join(input.UserConfigDir, "tell", "config.yaml")
	writeFile(t, user, `notify:
  via:
    - apprise
    - apprise: {tag: phone, config: first.yaml, format: text}
    - herdr: {session: step-session}
  fallback_on: [not_sent, failed]
  fallback_notice: title
apprise: {config: default.yaml, tag: personal, format: markdown}
herdr: {session: default-session}
`)
	shared := filepath.Join(input.CWD, "tell.yaml")
	writeFile(t, shared, "apprise: {tag: shared}\n")
	cfg, err := config.Load(input)
	if err != nil {
		t.Fatal(err)
	}
	steps, err := config.EffectiveNotifySteps(cfg)
	if err != nil {
		t.Fatal(err)
	}
	want := []config.NotifyStep{
		{Via: "apprise", Config: filepath.Join(input.UserConfigDir, "tell", "default.yaml"), Tag: "shared", Format: "markdown"},
		{Via: "apprise", Config: filepath.Join(input.UserConfigDir, "tell", "first.yaml"), Tag: "phone", Format: "text"},
		{Via: "herdr", Session: "step-session"},
	}
	if !reflect.DeepEqual(steps, want) || cfg.Notify.Via != "apprise" || len(cfg.Notify.Steps) != 3 || !reflect.DeepEqual(cfg.Notify.FallbackOn, []string{"not_sent", "failed"}) || cfg.Notify.FallbackNotice != "title" {
		t.Fatalf("resolved cascade: cfg=%+v steps=%+v", cfg.Notify, steps)
	}
	input.Overrides = map[string]config.Value{
		"apprise.tag":    {Text: "override", Source: "flag:--apprise-tag"},
		"apprise.format": {Text: "html", Source: "env:TELL_APPRISE_FORMAT"},
		"herdr.session":  {Text: "override-session", Source: "mcp:notify"},
	}
	cfg, err = config.Load(input)
	if err != nil {
		t.Fatal(err)
	}
	steps, err = config.EffectiveNotifySteps(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if steps[0].Tag != "override" || steps[1].Tag != "override" || steps[0].Format != "html" || steps[1].Format != "html" || steps[2].Session != "override-session" {
		t.Fatalf("one-shot overrides did not apply to each matching step: %+v", steps)
	}

	// A higher file layer replaces the ordered list wholesale rather than merging it.
	repository := filepath.Join(input.CWD, "..", "worktree-metadata", "tell.yaml")
	writeFile(t, repository, "notify: {via: [stderr]}\n")
	input.Overrides = nil
	cfg, err = config.Load(input)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Notify.Steps) != 1 || cfg.Notify.Steps[0].Via != "stderr" || cfg.Origins["notify.via"] != repository {
		t.Fatalf("higher list layer did not replace lower list: %+v", cfg.Notify)
	}

	// A higher string via replaces the cascade and its inherited fallback settings
	// instead of making every command in that repository a config error.
	writeFile(t, repository, "notify: {via: stderr}\n")
	cfg, err = config.Load(input)
	if err != nil || cfg.Notify.Via != "stderr" || len(cfg.Notify.Steps) != 0 || len(cfg.Notify.FallbackOn) != 0 || cfg.Notify.FallbackNotice != "" {
		t.Fatalf("higher string layer did not replace lower cascade: %+v %v", cfg.Notify, err)
	}

	// A via override deliberately converts the cascade to one selected route.
	input.Overrides = map[string]config.Value{"notify.via": {Text: "desktop", Source: "flag:--via"}}
	cfg, err = config.Load(input)
	if err != nil || cfg.Notify.Via != "desktop" || len(cfg.Notify.Steps) != 0 {
		t.Fatalf("via override did not disable cascade: %+v %v", cfg.Notify, err)
	}
}

// Invalid or ambiguous cascades must fail config loading before a provider can run.
func TestNotifyCascadeStrictValidation(t *testing.T) {
	for _, data := range []string{
		"notify: {via: []}\n",
		"notify:\n  via: [apprise, {apprise: {tag: phone}, herdr: {session: x}}]\n",
		"notify: {via: [{apprise: {unknown: value}}]}\n",
		"notify: {via: [{stderr: {tag: value}}]}\n",
		"notify: {via: [{apprise: {urls_env: 'BAD-NAME'}}]}\n",
		"notify: {via: [{apprise: {urls_env: URLS, config: config.yaml}}]}\n",
		"notify: {via: [{apprise: {urls_env: URLS, tag: phone}}]}\n",
		// Inherited defaults must not silently disappear when choosing URL-based targets.
		"notify: {via: [{apprise: {urls_env: URLS}}]}\napprise: {tag: phone}\n",
		"notify: {via: [{apprise: {urls_env: URLS}}]}\napprise: {config: config.yaml}\n",
		"notify: {via: [apprise], fallback_on: [uncertain]}\n",
		"notify: {via: [apprise], fallback_on: [config]}\n",
		"notify: {via: [apprise], fallback_on: [usage]}\n",
		"notify: {via: [apprise], fallback_notice: invalid}\n",
		"notify: {via: [command, stderr]}\n",
		"notify: {via: apprise, fallback_on: [not_sent]}\n",
		"notify: {via: apprise, fallback_notice: title}\n",
		// A missing or malformed iMessage handle must fail before Messages runs.
		"notify: {via: imessage}\n",
		"notify: {via: [imessage, stderr]}\n",
		"notify: {via: imessage}\nimessage: {to: '-e'}\n",
		"notify: {via: imessage}\nimessage: {to: '5551234567'}\n",
		"notify: {via: [{imessage: {to: 'a@b'}}]}\n",
		"notify: {via: [{imessage: {to: '+15551234567', session: x}}]}\n",
		"notify: {via: [{alert: {wait: 0s}}]}\n",
		"notify: {via: [{alert: {wait: -5s}}]}\n",
		"notify: {via: [{alert: {wait: soon}}]}\n",
		"notify: {via: [{alert: {tag: phone}}]}\n",
		// normal is notify.via; only low, high, and critical name levels.
		"notify: {levels: {normal: stderr}}\n",
		"notify: {levels: {urgent: stderr}}\n",
		"notify: {levels: {high: [command]}}\n",
	} {
		input := fixture(t)
		file := filepath.Join(input.UserConfigDir, "tell", "config.yaml")
		writeFile(t, file, data)
		if _, err := config.Load(input); err == nil {
			t.Errorf("accepted invalid notify config %q", data)
		}
	}
	input := fixture(t)
	writeFile(t, filepath.Join(input.UserConfigDir, "tell", "config.yaml"), "notify: {via: [alert, {alert: {wait: 15s}}]}\n")
	if cfg, err := config.Load(input); err != nil || cfg.Notify.Steps[0].AlertWait() != 2*time.Minute || cfg.Notify.Steps[1].AlertWait() != 15*time.Second {
		t.Fatalf("alert waits: %+v %v", cfg.Notify.Steps, err)
	}
	input = fixture(t)
	writeFile(t, filepath.Join(input.CWD, "tell.yaml"), "notify: {via: [stderr, desktop]}\n")
	if _, err := config.Load(input); err == nil || !strings.Contains(err.Error(), "personal routing") {
		t.Fatalf("shared cascade was accepted: %v", err)
	}
	input = fixture(t)
	writeFile(t, filepath.Join(input.CWD, "tell.yaml"), "imessage: {to: '+15551234567'}\n")
	if _, err := config.Load(input); err == nil || !strings.Contains(err.Error(), "personal routing") {
		t.Fatalf("shared imessage.to was accepted: %v", err)
	}
	input = fixture(t)
	writeFile(t, filepath.Join(input.CWD, "tell.yaml"), "notify: {levels: {critical: desktop}}\n")
	if _, err := config.Load(input); err == nil || !strings.Contains(err.Error(), "personal routing") {
		t.Fatalf("shared notify.levels was accepted: %v", err)
	}
	input = fixture(t)
	writeFile(t, filepath.Join(input.UserConfigDir, "tell", "config.yaml"), "notify: {via: [imessage, {imessage: {to: friend@example.com}}]}\nimessage: {to: '+15551234567'}\n")
	if cfg, err := config.Load(input); err != nil {
		t.Fatal(err)
	} else if steps, _ := config.EffectiveNotifySteps(cfg); len(steps) != 2 || steps[0].To != "+15551234567" || steps[1].To != "friend@example.com" {
		t.Fatalf("personal imessage handles did not resolve: %+v", steps)
	}

	input = fixture(t)
	file := filepath.Join(input.UserConfigDir, "tell", "config.yaml")
	writeFile(t, file, "notify: {via: [{apprise: {urls_env: PROVIDER_URLS}}]}\n")
	input.Overrides = map[string]config.Value{"apprise.tag": {Text: "one-shot", Source: "env:TELL_APPRISE_TAG"}}
	if _, err := config.Load(input); err == nil || !strings.Contains(err.Error(), "urls_env") {
		t.Fatalf("one-shot tag did not conflict with urls_env: %v", err)
	}

	input = fixture(t)
	file = filepath.Join(input.UserConfigDir, "tell", "config.yaml")
	writeFile(t, file, "notify: {via: [command, stderr], fallback_on: [failed], fallback_notice: title}\n")
	input.Overrides = map[string]config.Value{"notify.via": {Text: "stderr", Source: "flag:--via"}}
	cfg, err := config.Load(input)
	if err != nil || cfg.Notify.Via != "stderr" || len(cfg.Notify.Steps) != 0 || len(cfg.Notify.FallbackOn) != 0 || cfg.Notify.FallbackNotice != "" {
		t.Fatalf("via override did not disable an unselected command step: %+v %v", cfg.Notify, err)
	}
}

// Config inspection carries only URLs environment-variable names, never their values.
func TestNotifyCascadeInspectionDoesNotReadProviderValues(t *testing.T) {
	input := fixture(t)
	file := filepath.Join(input.UserConfigDir, "tell", "config.yaml")
	writeFile(t, file, "notify: {via: [{apprise: {urls_env: PRIVATE_URLS}}]}\n")
	t.Setenv("PRIVATE_URLS", "https://user:private-url-secret@example.invalid")
	cfg, err := config.Load(input)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "private-url-secret") || !strings.Contains(string(encoded), "PRIVATE_URLS") || strings.Contains(cfg.Values()["notify.via"], "private-url-secret") {
		t.Fatalf("cascade inspection exposed environment contents: %s", encoded)
	}
}

// Regression: NotifyStep JSON round-trip must preserve every step option across
// all routes, including imessage.to.
func TestNotifyStepJSONRoundTripPreservesAllOptions(t *testing.T) {
	steps := []config.NotifyStep{
		{Via: "desktop"},
		{Via: "apprise", Config: "/etc/apprise.yaml", Tag: "ops", Format: "markdown"},
		{Via: "apprise", UrlsEnv: "APPRISE_OPS_URLS"},
		{Via: "shoutrrr", UrlsEnv: "SHOUTRRR_URLS"},
		{Via: "herdr", Session: "work"},
		{Via: "imessage", To: "+15551234567"},
		{Via: "alert", Wait: "45s"},
		{Via: "pushover", Pushover: config.Pushover{
			TokenEnv: "PO_TOKEN", UserEnv: "PO_USER", Priority: "emergency",
			Retry: "1m", Expire: "30m", Device: "phone",
		}},
	}
	encoded, err := json.Marshal(steps)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `{"imessage":{"to":"+15551234567"}}`) {
		t.Fatalf("imessage.to dropped from JSON: %s", encoded)
	}
	var decoded []config.NotifyStep
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded, steps) {
		t.Fatalf("round-trip mismatch:\ngot:  %+v\nwant: %+v", decoded, steps)
	}
}

// Regression: overriding notify.via with a single route must keep inherited
// fallback_on and fallback_notice whenever notify.levels still has a cascade.
func TestSingleRouteViaOverridePreservesFallbackWhenLevelsCascade(t *testing.T) {
	input := fixture(t)
	writeFile(t, filepath.Join(input.UserConfigDir, "tell", "config.yaml"), `
notify:
  via: [desktop, stderr]
  fallback_on: [not_sent, failed]
  fallback_notice: title
  levels:
    critical: [alert, stderr]
`)
	writeFile(t, filepath.Join(filepath.Dir(input.CWD), "worktree-metadata", "tell.yaml"), "notify: {via: desktop}\n")
	cfg, err := config.Load(input)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Notify.Via != "desktop" || len(cfg.Notify.Steps) != 0 {
		t.Fatalf("unexpected notify.via: %+v", cfg.Notify)
	}
	if !reflect.DeepEqual(cfg.Notify.FallbackOn, []string{"not_sent", "failed"}) || cfg.Notify.FallbackNotice != "title" {
		t.Fatalf("fallback settings were wiped despite level cascade: %+v", cfg.Notify)
	}

	input.Overrides = map[string]config.Value{"notify.via": {Text: "stderr", Source: "flag:--via"}}
	cfg, err = config.Load(input)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg.Notify.FallbackOn, []string{"not_sent", "failed"}) || cfg.Notify.FallbackNotice != "title" {
		t.Fatalf("flag override wiped fallback settings despite level cascade: %+v", cfg.Notify)
	}
}

// Inbox config must support single route, levels, cascades, and listen.routes
// notify actions, enforce url/url_env mutual exclusivity and URL constraints,
// strip inbox.token_env from ProviderEnv, and avoid leaking URLs in step labels.
func TestInboxConfigValidationAndProviderEnvStripping(t *testing.T) {
	input := fixture(t)
	user := filepath.Join(input.UserConfigDir, "tell", "config.yaml")
	writeFile(t, user, `notify:
  via:
    - inbox
    - inbox: {url_env: REMOTE_INBOX_URL, token_env: REMOTE_INBOX_TOKEN, machine: work-a, urgency: high}
    - stderr
  levels:
    critical:
      - inbox: {urgency: high}
      - stderr
inbox:
  url: http://127.0.0.1:8766
  token_env: LOCAL_INBOX_TOKEN
  machine: baja
listen:
  slack: {app_token_env: SLACK_APP_TOKEN}
  routes:
    - name: ping
      source: slack
      type: app_mention
      notify:
        message: "mention ${id}"
        via: inbox
`)
	cfg, err := config.Load(input)
	if err != nil {
		t.Fatalf("valid inbox config failed: %v", err)
	}
	steps, err := config.EffectiveNotifySteps(cfg)
	if err != nil {
		t.Fatalf("EffectiveNotifySteps: %v", err)
	}
	if len(steps) != 3 || steps[0].Inbox.URL != "http://127.0.0.1:8766" || steps[0].Inbox.TokenEnv != "LOCAL_INBOX_TOKEN" || steps[0].Inbox.Machine != "baja" {
		t.Fatalf("step 0 = %+v", steps[0])
	}
	// Step 1 specifies url_env and must NOT inherit top-level url.
	if steps[1].Inbox.URL != "" || steps[1].Inbox.URLEnv != "REMOTE_INBOX_URL" || steps[1].Inbox.TokenEnv != "REMOTE_INBOX_TOKEN" || steps[1].Inbox.Machine != "work-a" || steps[1].Inbox.Urgency != "high" {
		t.Fatalf("step 1 = %+v", steps[1])
	}
	if got := config.NotifyStepLabel(steps[0]); got != "inbox:baja" {
		t.Fatalf("label[0] = %q, want inbox:baja", got)
	}
	if got := config.NotifyStepLabel(config.NotifyStep{Via: "inbox", Inbox: config.Inbox{URLEnv: "REMOTE_INBOX_URL"}}); got != "inbox:REMOTE_INBOX_URL" {
		t.Fatalf("url_env label = %q", got)
	}
	if got := config.NotifyStepLabel(config.NotifyStep{Via: "inbox", Inbox: config.Inbox{URL: "http://127.0.0.1:8766"}}); strings.Contains(got, "127.0.0.1") || got != "inbox" {
		t.Fatalf("raw URL leaked into step label: %q", got)
	}

	// JSON roundtrip for NotifyStep with inbox options.
	encoded, err := json.Marshal(steps[1])
	if err != nil {
		t.Fatal(err)
	}
	var decoded config.NotifyStep
	if err := json.Unmarshal(encoded, &decoded); err != nil || decoded != steps[1] {
		t.Fatalf("roundtrip = %+v err=%v, want %+v", decoded, err, steps[1])
	}

	// ProviderEnv must strip both top-level and step inbox token_env vars.
	env := cfg.ProviderEnv([]string{"LOCAL_INBOX_TOKEN=secret1", "REMOTE_INBOX_TOKEN=secret2", "KEEP=ok"})
	if !reflect.DeepEqual(env, []string{"KEEP=ok"}) {
		t.Fatalf("ProviderEnv did not strip inbox token_env: %v", env)
	}

	for _, tc := range []struct {
		name string
		yaml string
		want string
	}{
		{"both url and url_env top-level", "notify: {via: inbox}\ninbox: {url: 'http://127.0.0.1:8766', url_env: U, token_env: T}\n", "cannot be used together"},
		{"both url and url_env in step", "notify: {via: [{inbox: {url: 'http://127.0.0.1:8766', url_env: U, token_env: T}}]}\n", "cannot be used together"},
		{"missing url", "notify: {via: inbox}\ninbox: {token_env: T}\n", "inbox.url or inbox.url_env"},
		{"missing token_env", "notify: {via: inbox}\ninbox: {url: 'http://127.0.0.1:8766'}\n", "inbox.token_env"},
		{"userinfo in url", "notify: {via: inbox}\ninbox: {url: 'http://user@127.0.0.1:8766', token_env: T}\n", "credentials"},
		{"query in url", "notify: {via: inbox}\ninbox: {url: 'http://127.0.0.1:8766/v1/events?a=1', token_env: T}\n", "query"},
		{"bad machine", "notify: {via: inbox}\ninbox: {url: 'http://127.0.0.1:8766', token_env: T, machine: 'bad host'}\n", "machine"},
		{"bad urgency", "notify: {via: inbox}\ninbox: {url: 'http://127.0.0.1:8766', token_env: T, urgency: critical}\n", "urgency"},
		{"listen route missing inbox config", "listen:\n  slack: {app_token_env: S}\n  routes:\n    - name: r\n      source: slack\n      type: app_mention\n      notify: {message: hi, via: inbox}\n", "listen.routes notify via inbox"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := fixture(t)
			writeFile(t, filepath.Join(in.UserConfigDir, "tell", "config.yaml"), tc.yaml)
			_, err := config.Load(in)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want substring %q", err, tc.want)
			}
		})
	}
}
