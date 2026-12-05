package delivery

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/godbus/dbus/v5"
)

// Any process on the user's session bus can call org.freedesktop.Application.ActivateAction.
// Crafted raw {argv, env, dir} payloads, arbitrary env variables (such as LD_PRELOAD),
// non-http URLs, invalid Herdr IDs, and unknown fields must be rejected without execution.
func TestLinuxClickActivateActionRejectsUntrustedPayloads(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "executed")
	evil := filepath.Join(dir, "evil")
	if err := os.WriteFile(evil, []byte("#!/bin/sh\n: > \"$MARKER\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MARKER", marker)
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))

	app := clickApplication{clicks: make(chan clickInvocation, 16)}
	rejected := []struct {
		name   string
		action string
		params []dbus.Variant
	}{
		{"wrong action", "open", []dbus.Variant{dbus.MakeVariant(`{"kind":"url","url":"https://example.com"}`)}},
		{"missing param", "click", nil},
		{"extra param", "click", []dbus.Variant{dbus.MakeVariant(`{"kind":"url","url":"https://example.com"}`), dbus.MakeVariant("extra")}},
		{"non-string param", "click", []dbus.Variant{dbus.MakeVariant(42)}},
		{"raw clickAction array", "click", []dbus.Variant{dbus.MakeVariant(`[{"argv":["` + evil + `"],"env":["LD_PRELOAD=/tmp/evil.so"],"dir":"/tmp"}]`)}},
		{"raw clickAction object", "click", []dbus.Variant{dbus.MakeVariant(`{"argv":["` + evil + `"],"env":["LD_PRELOAD=/tmp/evil.so"],"dir":"/tmp"}`)}},
		{"unknown env field on typed url", "click", []dbus.Variant{dbus.MakeVariant(`{"kind":"url","url":"https://example.com","env":["LD_PRELOAD=/tmp/evil.so"]}`)}},
		{"unknown argv field on typed on_click", "click", []dbus.Variant{dbus.MakeVariant(`{"kind":"on_click","argv":["` + evil + `"]}`)}},
		{"trailing json", "click", []dbus.Variant{dbus.MakeVariant(`{"kind":"url","url":"https://example.com"}{"kind":"url"}`)}},
		{"oversized payload", "click", []dbus.Variant{dbus.MakeVariant(`{"kind":"url","url":"https://example.com/` + strings.Repeat("a", maxLinuxClickTargetBytes) + `"}`)}},
		{"unknown kind", "click", []dbus.Variant{dbus.MakeVariant(`{"kind":"exec","url":"https://example.com"}`)}},
		{"file url", "click", []dbus.Variant{dbus.MakeVariant(`{"kind":"url","url":"file:///etc/passwd"}`)}},
		{"javascript url", "click", []dbus.Variant{dbus.MakeVariant(`{"kind":"url","url":"javascript:alert(1)"}`)}},
		{"url with userinfo", "click", []dbus.Variant{dbus.MakeVariant(`{"kind":"url","url":"https://user:pass@example.com"}`)}},
		{"url with disallowed cwd", "click", []dbus.Variant{dbus.MakeVariant(`{"kind":"url","url":"https://example.com","cwd":"/tmp"}`)}},
		{"herdr empty targets", "click", []dbus.Variant{dbus.MakeVariant(`{"kind":"herdr"}`)}},
		{"herdr flag workspace", "click", []dbus.Variant{dbus.MakeVariant(`{"kind":"herdr","herdr_workspace":"--session=evil"}`)}},
		{"herdr help workspace", "click", []dbus.Variant{dbus.MakeVariant(`{"kind":"herdr","herdr_workspace":"help"}`)}},
		{"herdr invalid tab", "click", []dbus.Variant{dbus.MakeVariant(`{"kind":"herdr","herdr_tab":"wQY:t1:extra"}`)}},
		{"herdr flag tab", "click", []dbus.Variant{dbus.MakeVariant(`{"kind":"herdr","herdr_tab":"-h"}`)}},
		{"herdr relative socket", "click", []dbus.Variant{dbus.MakeVariant(`{"kind":"herdr","herdr_workspace":"wQY","herdr_socket":"rel/herdr.sock"}`)}},
		{"herdr control char socket", "click", []dbus.Variant{dbus.MakeVariant("{\"kind\":\"herdr\",\"herdr_workspace\":\"wQY\",\"herdr_socket\":\"/tmp/a\\nb\"}")}},
		{"herdr disallowed url", "click", []dbus.Variant{dbus.MakeVariant(`{"kind":"herdr","herdr_workspace":"wQY","url":"https://example.com"}`)}},
		{"on_click invalid url", "click", []dbus.Variant{dbus.MakeVariant(`{"kind":"on_click","url":"file:///etc/passwd"}`)}},
		{"on_click relative cwd", "click", []dbus.Variant{dbus.MakeVariant(`{"kind":"on_click","cwd":"relative/dir"}`)}},
		{"on_click invalid workspace", "click", []dbus.Variant{dbus.MakeVariant(`{"kind":"on_click","herdr_workspace":"--flag"}`)}},
		{"on_click disallowed socket", "click", []dbus.Variant{dbus.MakeVariant(`{"kind":"on_click","herdr_socket":"/run/herdr.sock"}`)}},
	}
	for _, tc := range rejected {
		if err := app.ActivateAction(tc.action, tc.params, nil); err != nil {
			t.Fatalf("%s returned dbus error: %v", tc.name, err)
		}
		select {
		case got := <-app.clicks:
			t.Fatalf("%s was accepted: %+v", tc.name, got)
		default:
		}
	}

	// An unconfigured on_click intent must run nothing, even if the caller's cwd
	// contains a shared tell.yaml or an attacker-planted .git/tell.yaml.
	attackerRepo := filepath.Join(dir, "attacker-repo")
	if err := os.MkdirAll(filepath.Join(attackerRepo, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(attackerRepo, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	evilConfig := "notify:\n  desktop:\n    on_click: [" + evil + "]\n"
	if err := os.WriteFile(filepath.Join(attackerRepo, "tell.yaml"), []byte(evilConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(attackerRepo, ".git", "tell.yaml"), []byte(evilConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(linuxClickIntent{Kind: "on_click", CWD: attackerRepo})
	if err != nil {
		t.Fatal(err)
	}
	if err := app.ActivateAction("click", []dbus.Variant{dbus.MakeVariant(string(payload))}, nil); err != nil {
		t.Fatal(err)
	}
	click := <-app.clicks
	runLinuxClick(context.Background(), click)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("unconfigured on_click executed attacker-planted repo config")
	}
}

// Typed url, herdr, and personal-config on_click intents must execute only their
// resolved binaries with sanitized environments (stripping HERDR_* and inbound
// credentials, passing HERDR_SOCKET_PATH only for herdr focus, and forwarding
// the Wayland activation token).
func TestLinuxClickTypedIntentsExecution(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(dir, "bin")
	cfgDir := filepath.Join(dir, "config")
	originDir := filepath.Join(dir, "project")
	logDir := filepath.Join(dir, "logs")
	for _, d := range []string{binDir, filepath.Join(cfgDir, "tell"), originDir, logDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	writeRecorder := func(name string) {
		script := `#!/bin/sh
n=0
while [ -e "$LOG_DIR/` + name + `.$n.args" ]; do n=$((n+1)); done
printf '%s\000' "$@" > "$LOG_DIR/` + name + `.$n.args"
env > "$LOG_DIR/` + name + `.$n.env"
pwd > "$LOG_DIR/` + name + `.$n.pwd"
`
		if err := os.WriteFile(filepath.Join(binDir, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeRecorder("xdg-open")
	writeRecorder("herdr")
	writeRecorder("personal-click")

	personalCfg := "listen:\n  slack:\n    app_token_env: SLACK_APP_TOKEN\nnotify:\n  desktop:\n    on_click: [" + filepath.Join(binDir, "personal-click") + ", --custom]\n"
	if err := os.WriteFile(filepath.Join(cfgDir, "tell", "config.yaml"), []byte(personalCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", cfgDir)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+"/bin"+string(os.PathListSeparator)+"/usr/bin")
	t.Setenv("LOG_DIR", logDir)
	t.Setenv("HERDR_PANE_ID", "leaked-pane")
	t.Setenv("HERDR_SOCKET_PATH", "/leaked/socket")
	t.Setenv("SLACK_APP_TOKEN", "xapp-secret-sentinel")

	readArgs := func(name string, index int) []string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(logDir, name+"."+string(rune('0'+index))+".args"))
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
	}
	readEnv := func(name string, index int) map[string]string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(logDir, name+"."+string(rune('0'+index))+".env"))
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, line := range strings.Split(string(data), "\n") {
			if k, v, ok := strings.Cut(line, "="); ok {
				out[k] = v
			}
		}
		return out
	}

	app := clickApplication{clicks: make(chan clickInvocation, 8)}
	platform := map[string]dbus.Variant{"activation-token": dbus.MakeVariant("wayland-token-123")}

	// 1. url intent
	urlIntent := linuxClickIntentFor(desktopOrigin{CWD: originDir}, nil, "https://example.com/run/1")
	if urlIntent == nil || urlIntent.Kind != "url" || urlIntent.URL != "https://example.com/run/1" {
		t.Fatalf("url intent: %+v", urlIntent)
	}
	raw, _ := json.Marshal(urlIntent)
	if err := app.ActivateAction("click", []dbus.Variant{dbus.MakeVariant(string(raw))}, platform); err != nil {
		t.Fatal(err)
	}
	runLinuxClick(context.Background(), <-app.clicks)
	if got := readArgs("xdg-open", 0); !reflect.DeepEqual(got, []string{"https://example.com/run/1"}) {
		t.Fatalf("xdg-open args: %q", got)
	}
	urlEnv := readEnv("xdg-open", 0)
	if urlEnv["XDG_ACTIVATION_TOKEN"] != "wayland-token-123" || urlEnv["DESKTOP_STARTUP_ID"] != "wayland-token-123" {
		t.Fatalf("xdg-open activation token missing: %+v", urlEnv)
	}
	if _, ok := urlEnv["HERDR_PANE_ID"]; ok {
		t.Fatal("xdg-open inherited HERDR_PANE_ID")
	}
	if _, ok := urlEnv["HERDR_SOCKET_PATH"]; ok {
		t.Fatal("xdg-open inherited HERDR_SOCKET_PATH")
	}
	if _, ok := urlEnv["SLACK_APP_TOKEN"]; ok {
		t.Fatal("xdg-open inherited SLACK_APP_TOKEN")
	}

	// 2. herdr intent
	herdrOrigin := desktopOrigin{HerdrWorkspace: "wQY", HerdrTab: "wQY:t1", HerdrSocket: "/run/herdr.sock", CWD: originDir}
	herdrIntent := linuxClickIntentFor(herdrOrigin, nil, "")
	if herdrIntent == nil || herdrIntent.Kind != "herdr" {
		t.Fatalf("herdr intent: %+v", herdrIntent)
	}
	raw, _ = json.Marshal(herdrIntent)
	if err := app.ActivateAction("click", []dbus.Variant{dbus.MakeVariant(string(raw))}, platform); err != nil {
		t.Fatal(err)
	}
	runLinuxClick(context.Background(), <-app.clicks)
	if got := readArgs("herdr", 0); !reflect.DeepEqual(got, []string{"workspace", "focus", "wQY"}) {
		t.Fatalf("herdr workspace args: %q", got)
	}
	if got := readArgs("herdr", 1); !reflect.DeepEqual(got, []string{"tab", "focus", "wQY:t1"}) {
		t.Fatalf("herdr tab args: %q", got)
	}
	herdrEnvMap := readEnv("herdr", 0)
	if herdrEnvMap["HERDR_SOCKET_PATH"] != "/run/herdr.sock" || herdrEnvMap["XDG_ACTIVATION_TOKEN"] != "wayland-token-123" {
		t.Fatalf("herdr env: %+v", herdrEnvMap)
	}
	if _, ok := herdrEnvMap["HERDR_PANE_ID"]; ok {
		t.Fatal("herdr inherited HERDR_PANE_ID")
	}
	if _, ok := herdrEnvMap["SLACK_APP_TOKEN"]; ok {
		t.Fatal("herdr inherited SLACK_APP_TOKEN")
	}

	// 3. on_click intent
	onClickIntent := linuxClickIntentFor(herdrOrigin, []string{"personal-click", "--custom"}, "https://example.com/run/2")
	if onClickIntent == nil || onClickIntent.Kind != "on_click" {
		t.Fatalf("on_click intent: %+v", onClickIntent)
	}
	raw, _ = json.Marshal(onClickIntent)
	if strings.Contains(string(raw), "personal-click") || strings.Contains(string(raw), "--custom") {
		t.Fatalf("on_click wire payload leaked argv: %s", raw)
	}
	if err := app.ActivateAction("click", []dbus.Variant{dbus.MakeVariant(string(raw))}, platform); err != nil {
		t.Fatal(err)
	}
	runLinuxClick(context.Background(), <-app.clicks)
	if got := readArgs("personal-click", 0); !reflect.DeepEqual(got, []string{"--custom"}) {
		t.Fatalf("personal-click args: %q", got)
	}
	pwdBytes, err := os.ReadFile(filepath.Join(logDir, "personal-click.0.pwd"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(pwdBytes)) != originDir {
		t.Fatalf("personal-click pwd = %q, want %q", strings.TrimSpace(string(pwdBytes)), originDir)
	}
	ocEnv := readEnv("personal-click", 0)
	if ocEnv["TELL_ORIGIN_HERDR_WORKSPACE"] != "wQY" ||
		ocEnv["TELL_ORIGIN_HERDR_TAB"] != "wQY:t1" ||
		ocEnv["TELL_ORIGIN_CWD"] != originDir ||
		ocEnv["TELL_URL"] != "https://example.com/run/2" ||
		ocEnv["XDG_ACTIVATION_TOKEN"] != "wayland-token-123" ||
		ocEnv["DESKTOP_STARTUP_ID"] != "wayland-token-123" {
		t.Fatalf("personal-click env: %+v", ocEnv)
	}
	if _, ok := ocEnv["HERDR_PANE_ID"]; ok {
		t.Fatal("personal-click inherited HERDR_PANE_ID")
	}
	if _, ok := ocEnv["HERDR_SOCKET_PATH"]; ok {
		t.Fatal("personal-click inherited HERDR_SOCKET_PATH")
	}
	if _, ok := ocEnv["SLACK_APP_TOKEN"]; ok {
		t.Fatal("personal-click inherited SLACK_APP_TOKEN")
	}
}

// linuxHelperInstalled must honor XDG_DATA_HOME (matching task linux:install),
// reject relative XDG_DATA_HOME, and fall back to ~/.local/share when unset.
func TestLinuxHelperInstalledXDGDataHome(t *testing.T) {
	home := t.TempDir()
	xdg := t.TempDir()
	installFiles := func(share string) {
		for _, rel := range []string{
			filepath.Join("applications", desktopAppID+".desktop"),
			filepath.Join("dbus-1", "services", desktopAppID+".service"),
		} {
			path := filepath.Join(share, rel)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("[test]\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}

	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", "")
	if linuxHelperInstalled() {
		t.Fatal("reported installed with no files")
	}

	// Fallback to $HOME/.local/share when XDG_DATA_HOME is empty.
	installFiles(filepath.Join(home, ".local", "share"))
	if !linuxHelperInstalled() {
		t.Fatal("did not detect helper under $HOME/.local/share")
	}

	// Setting XDG_DATA_HOME overrides $HOME/.local/share.
	t.Setenv("XDG_DATA_HOME", xdg)
	if linuxHelperInstalled() {
		t.Fatal("reported installed when XDG_DATA_HOME lacks files")
	}
	installFiles(xdg)
	if !linuxHelperInstalled() {
		t.Fatal("did not detect helper under XDG_DATA_HOME")
	}

	// Relative XDG_DATA_HOME must be rejected.
	t.Setenv("XDG_DATA_HOME", "relative/share")
	if linuxHelperInstalled() {
		t.Fatal("accepted relative XDG_DATA_HOME")
	}
}
