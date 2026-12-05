package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/brettinternet/tell/internal/config"
	"github.com/godbus/dbus/v5"
)

// The Linux click helper is tell itself, registered by `task linux:install` as
// a D-Bus-activatable application. GNOME activates it on click, after the
// posting tell has exited, and passes a closed, typed click intent as the
// action target.
const (
	desktopAppID             = "com.brettinternet.tell"
	desktopAppPath           = dbus.ObjectPath("/com/brettinternet/tell")
	gtkName                  = "org.gtk.Notifications"
	maxLinuxClickTargetBytes = 4096
)

func linuxDataDir() string {
	if dir := os.Getenv("XDG_DATA_HOME"); dir != "" {
		if !filepath.IsAbs(dir) {
			return ""
		}
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".local", "share")
}

func linuxUserConfigDir() string {
	if dir := os.Getenv("XDG_CONFIG_HOME"); dir != "" {
		if !filepath.IsAbs(dir) {
			return ""
		}
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".config")
}

// loadLinuxPersonalConfig loads only the user's personal config file so D-Bus
// callers can never redirect config discovery into an attacker-controlled
// directory or shared tell.yaml.
func loadLinuxPersonalConfig() (config.Config, error) {
	dir := linuxUserConfigDir()
	if dir == "" {
		return config.Config{}, nil
	}
	path := filepath.Join(dir, "tell", "config.yaml")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return config.Config{}, nil
	}
	return config.Load(config.Input{CWD: filepath.Dir(path), File: &path})
}

// linuxHelperInstalled reports whether the desktop entry and D-Bus service
// that make tell activatable exist under XDG_DATA_HOME (or ~/.local/share).
func linuxHelperInstalled() bool {
	share := linuxDataDir()
	if share == "" {
		return false
	}
	for _, path := range []string{
		filepath.Join(share, "applications", desktopAppID+".desktop"),
		filepath.Join(share, "dbus-1", "services", desktopAppID+".service"),
	} {
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
			return false
		}
	}
	return true
}

// sessionBus connects to the inherited session bus; like notify-send, it never
// discovers or autolaunches one.
func sessionBus(ctx context.Context) (*dbus.Conn, error) {
	address := os.Getenv("DBUS_SESSION_BUS_ADDRESS")
	if address == "" || address == "autolaunch:" {
		return nil, errors.New("no session bus")
	}
	return dbus.Connect(address, dbus.WithContext(ctx))
}

// gtkNotifications returns a session bus connection when the click helper is
// installed and the desktop shell serves org.gtk.Notifications (GNOME), or nil
// when the desktop route should use notify-send.
func gtkNotifications(ctx context.Context, timeout time.Duration) *dbus.Conn {
	if !linuxHelperInstalled() {
		return nil
	}
	conn, err := sessionBus(ctx)
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var owned bool
	if err := conn.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.NameHasOwner", 0, gtkName).Store(&owned); err != nil || !owned {
		_ = conn.Close()
		return nil
	}
	return conn
}

// linuxClickIntent is the closed wire payload sent in org.gtk.Notifications
// default-action-target and received by org.freedesktop.Application.ActivateAction.
// Any process on the session bus can call ActivateAction, so the payload carries
// only typed intent metadata, never caller-chosen argv or arbitrary env.
type linuxClickIntent struct {
	Kind           string `json:"kind"`
	URL            string `json:"url,omitempty"`
	App            string `json:"app,omitempty"`
	HerdrWorkspace string `json:"herdr_workspace,omitempty"`
	HerdrTab       string `json:"herdr_tab,omitempty"`
	HerdrSocket    string `json:"herdr_socket,omitempty"`
	CWD            string `json:"cwd,omitempty"`
}

func validHerdrWorkspace(id string) bool {
	return config.ValidIdentity(id) && id != "help"
}

func validHerdrTab(id string) bool {
	if config.ValidIdentity(id) && id != "help" {
		return true
	}
	workspace, tab, ok := strings.Cut(id, ":")
	return ok && validHerdrWorkspace(workspace) && config.ValidIdentity(tab) && tab != "help"
}

func validAbsPath(path string) bool {
	if !filepath.IsAbs(path) || len(path) > 4096 {
		return false
	}
	return !strings.ContainsFunc(path, func(r rune) bool {
		return r == 0 || unicode.IsControl(r)
	})
}

func validHeaderValue(value string, maxLen int) bool {
	if len(value) == 0 || len(value) > maxLen {
		return false
	}
	return !strings.ContainsFunc(value, func(r rune) bool {
		return r == 0 || unicode.IsControl(r)
	})
}

func validLinuxClickIntent(intent linuxClickIntent) bool {
	switch intent.Kind {
	case "url":
		return ValidURL(intent.URL) &&
			intent.App == "" && intent.HerdrWorkspace == "" && intent.HerdrTab == "" &&
			intent.HerdrSocket == "" && intent.CWD == ""
	case "herdr":
		if (intent.HerdrWorkspace == "" && intent.HerdrTab == "") ||
			intent.URL != "" || intent.App != "" || intent.CWD != "" {
			return false
		}
		if intent.HerdrWorkspace != "" && !validHerdrWorkspace(intent.HerdrWorkspace) {
			return false
		}
		if intent.HerdrTab != "" && !validHerdrTab(intent.HerdrTab) {
			return false
		}
		if intent.HerdrSocket != "" && !validAbsPath(intent.HerdrSocket) {
			return false
		}
		return true
	case "on_click":
		if intent.HerdrSocket != "" {
			return false
		}
		if intent.URL != "" && !ValidURL(intent.URL) {
			return false
		}
		if intent.App != "" && !validHeaderValue(intent.App, 256) {
			return false
		}
		if intent.HerdrWorkspace != "" && !validHerdrWorkspace(intent.HerdrWorkspace) {
			return false
		}
		if intent.HerdrTab != "" && !validHerdrTab(intent.HerdrTab) {
			return false
		}
		if intent.CWD != "" && !validAbsPath(intent.CWD) {
			return false
		}
		return true
	default:
		return false
	}
}

func decodeLinuxClickIntent(target string) (linuxClickIntent, bool) {
	if len(target) == 0 || len(target) > maxLinuxClickTargetBytes {
		return linuxClickIntent{}, false
	}
	dec := json.NewDecoder(strings.NewReader(target))
	dec.DisallowUnknownFields()
	var intent linuxClickIntent
	if err := dec.Decode(&intent); err != nil {
		return linuxClickIntent{}, false
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return linuxClickIntent{}, false
	}
	if !validLinuxClickIntent(intent) {
		return linuxClickIntent{}, false
	}
	return intent, true
}

func linuxClickIntentFor(origin desktopOrigin, onClick []string, url string) *linuxClickIntent {
	if len(onClick) > 0 {
		intent := linuxClickIntent{
			Kind:           "on_click",
			App:            origin.App,
			HerdrWorkspace: origin.HerdrWorkspace,
			HerdrTab:       origin.HerdrTab,
			CWD:            origin.CWD,
			URL:            url,
		}
		if !validLinuxClickIntent(intent) {
			return nil
		}
		return &intent
	}
	if url != "" {
		intent := linuxClickIntent{Kind: "url", URL: url}
		if !validLinuxClickIntent(intent) {
			return nil
		}
		return &intent
	}
	if origin.HerdrWorkspace != "" || origin.HerdrTab != "" {
		intent := linuxClickIntent{
			Kind:           "herdr",
			HerdrWorkspace: origin.HerdrWorkspace,
			HerdrTab:       origin.HerdrTab,
			HerdrSocket:    origin.HerdrSocket,
		}
		if !validLinuxClickIntent(intent) {
			return nil
		}
		return &intent
	}
	return nil
}

// notifyGTK posts as tell's desktop entry. Only a typed click intent, never
// message text or executable argv, is stored in the action target.
func notifyGTK(ctx context.Context, timeout time.Duration, conn *dbus.Conn, message Message, onClick []string) *Result {
	const route = "desktop"
	cwd, _ := os.Getwd()
	priority := "normal"
	if message.Type == "failure" {
		priority = "urgent"
	}
	notification := map[string]dbus.Variant{
		"title":    dbus.MakeVariant(message.Title),
		"body":     dbus.MakeVariant(message.Body),
		"priority": dbus.MakeVariant(priority),
	}
	if intent := linuxClickIntentFor(captureOrigin(os.Getenv, cwd), onClick, message.URL); intent != nil {
		target, err := json.Marshal(intent)
		if err != nil {
			return NewResult(route, "failed", "provider_failure", "could not encode desktop notification")
		}
		notification["default-action"] = dbus.MakeVariant("app.click")
		notification["default-action-target"] = dbus.MakeVariant(string(target))
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	id := strconv.FormatInt(time.Now().UnixNano(), 36)
	call := conn.Object(gtkName, "/org/gtk/Notifications").CallWithContext(ctx, gtkName+".AddNotification", dbus.FlagNoAutoStart, desktopAppID, id, notification)
	if call.Err != nil {
		if ctx.Err() != nil {
			return NewResult(route, "uncertain", "timeout", "provider interrupted after start; delivery may have occurred")
		}
		return NewResult(route, "failed", "provider_failure", "desktop notification provider reported failure")
	}
	return NewResult(route, "accepted", "", "")
}

type clickInvocation struct {
	intent linuxClickIntent
	token  string
}

// clickApplication implements org.freedesktop.Application for activation.
type clickApplication struct{ clicks chan clickInvocation }

func (app clickApplication) Activate(map[string]dbus.Variant) *dbus.Error { return nil }

func (app clickApplication) Open([]string, map[string]dbus.Variant) *dbus.Error { return nil }

func (app clickApplication) ActivateAction(name string, parameters []dbus.Variant, platform map[string]dbus.Variant) *dbus.Error {
	var target string
	if name != "click" || len(parameters) != 1 || parameters[0].Store(&target) != nil {
		return nil
	}
	intent, ok := decodeLinuxClickIntent(target)
	if !ok {
		return nil
	}
	// The activation token lets the opened window take focus on Wayland.
	var token string
	if value, present := platform["activation-token"]; present && value.Store(&token) == nil {
		if !validHeaderValue(token, 512) {
			token = ""
		}
	}
	select {
	case app.clicks <- clickInvocation{intent: intent, token: token}:
	default:
	}
	return nil
}

func runLinuxClick(ctx context.Context, click clickInvocation) {
	if !validLinuxClickIntent(click.intent) {
		return
	}
	cfg, cfgErr := loadLinuxPersonalConfig()
	baseEnv := herdrEnv()
	if cfgErr == nil {
		baseEnv = cfg.ChildEnv(baseEnv)
	}
	if click.token != "" {
		baseEnv = replaceEnvironment(baseEnv, "XDG_ACTIVATION_TOKEN", click.token)
		baseEnv = replaceEnvironment(baseEnv, "DESKTOP_STARTUP_ID", click.token)
	}
	switch click.intent.Kind {
	case "url":
		opener, err := exec.LookPath("xdg-open")
		if err != nil {
			return
		}
		_, _ = RunCommand(ctx, 10*time.Second, "desktop", opener, []string{click.intent.URL}, nil, baseEnv, "")
	case "herdr":
		herdr, err := exec.LookPath("herdr")
		if err != nil {
			return
		}
		env := baseEnv
		if click.intent.HerdrSocket != "" {
			env = replaceEnvironment(env, "HERDR_SOCKET_PATH", click.intent.HerdrSocket)
		}
		if click.intent.HerdrWorkspace != "" {
			_, _ = RunCommand(ctx, 10*time.Second, "desktop", herdr, []string{"workspace", "focus", click.intent.HerdrWorkspace}, nil, env, "")
		}
		if click.intent.HerdrTab != "" {
			_, _ = RunCommand(ctx, 10*time.Second, "desktop", herdr, []string{"tab", "focus", click.intent.HerdrTab}, nil, env, "")
		}
	case "on_click":
		if cfgErr != nil || len(cfg.Notify.DesktopOnClick) == 0 {
			return
		}
		env := baseEnv
		env = replaceEnvironment(env, "TELL_ORIGIN_APP", click.intent.App)
		env = replaceEnvironment(env, "TELL_ORIGIN_HERDR_WORKSPACE", click.intent.HerdrWorkspace)
		env = replaceEnvironment(env, "TELL_ORIGIN_HERDR_TAB", click.intent.HerdrTab)
		env = replaceEnvironment(env, "TELL_ORIGIN_CWD", click.intent.CWD)
		env = replaceEnvironment(env, "TELL_URL", click.intent.URL)
		dir := ""
		if click.intent.CWD != "" {
			if info, err := os.Stat(click.intent.CWD); err == nil && info.IsDir() {
				dir = click.intent.CWD
			}
		}
		argv := cfg.Notify.DesktopOnClick
		_, _ = RunCommand(ctx, 10*time.Second, "desktop", argv[0], argv[1:], nil, env, dir)
	}
}

// ServeDesktopClicks is the D-Bus-activated click helper. It executes validated
// typed click intents (10 seconds per command, output discarded), then exits
// once no click arrives for a few seconds.
func ServeDesktopClicks(ctx context.Context) error {
	conn, err := sessionBus(ctx)
	if err != nil {
		return errors.New("session bus is not available")
	}
	defer func() { _ = conn.Close() }()
	app := clickApplication{clicks: make(chan clickInvocation, 8)}
	if err := conn.Export(app, desktopAppPath, "org.freedesktop.Application"); err != nil {
		return errors.New("could not export the click helper")
	}
	if reply, err := conn.RequestName(desktopAppID, dbus.NameFlagDoNotQueue); err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		return errors.New("another click helper is running")
	}
	idle := time.NewTimer(10 * time.Second)
	defer idle.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-idle.C:
			return nil
		case click := <-app.clicks:
			runLinuxClick(ctx, click)
			idle.Reset(3 * time.Second)
		}
	}
}
