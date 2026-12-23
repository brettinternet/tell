package delivery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/brettinternet/tell/internal/config"
)

// Readiness contains only fixed diagnostics, never provider output or settings.
type Readiness struct {
	Route    string `json:"route"`
	Label    string `json:"label,omitempty"`
	Ready    bool   `json:"ready"`
	Reason   string `json:"reason"`
	Services *int   `json:"services,omitempty"`
	Presence string `json:"presence,omitempty"`
	// Provider and Permission describe the desktop route's active provider and,
	// for Tell.app, its notification authorization.
	Provider   string `json:"provider,omitempty"`
	Permission string `json:"permission,omitempty"`
}

// Doctor checks the selected route and routes with explicit configuration.
// It never delivers, starts services, or executes a personal command.
func Doctor(ctx context.Context, cfg config.Config) []Readiness {
	ctx = childContext(ctx, cfg)
	steps, err := config.EffectiveNotifySteps(cfg)
	if err != nil || len(steps) == 0 {
		steps = []config.NotifyStep{{Via: cfg.Notify.Via}}
	}
	explicitSelection := isOneShotOrigin(cfg.Origins["notify.via"]) || cfg.Notify.LevelSelected
	probes := make([]func() Readiness, 0, len(steps)+8)
	seenStep := make(map[config.NotifyStep]bool, len(steps))
	present := make(map[string]bool, len(steps))
	addStep := func(step config.NotifyStep) {
		seenStep[step] = true
		present[step.Via] = true
		probes = append(probes, func() Readiness {
			result := checkNotifyStep(ctx, cfg, step, runtime.GOOS)
			result.Label = config.NotifyStepLabel(step)
			if result.Label == result.Route {
				result.Label = ""
			}
			return result
		})
	}
	for _, step := range steps {
		addStep(step)
	}
	if !explicitSelection {
		for _, level := range config.NotifyLevels {
			route, ok := cfg.Notify.Levels[level]
			if !ok {
				continue
			}
			levelCfg := cfg
			levelCfg.Notify.Via, levelCfg.Notify.Steps = route.Via, route.Steps
			levelSteps, err := config.EffectiveNotifySteps(levelCfg)
			if err != nil || len(levelSteps) == 0 {
				levelSteps = []config.NotifyStep{{Via: levelCfg.Notify.Via}}
			}
			for _, step := range levelSteps {
				if seenStep[step] {
					continue
				}
				addStep(step)
			}
		}
	}
	for _, entry := range []struct {
		route      string
		configured bool
	}{
		{"apprise", cfg.Apprise.Config != "" || cfg.Apprise.Tag != "" || cfg.Apprise.Format != ""},
		{"shoutrrr", cfg.Shoutrrr.UrlsEnv != ""},
		{"imessage", cfg.IMessage.To != ""},
		{"pushover", cfg.Pushover != config.Pushover{}},
		{"inbox", cfg.Inbox != config.Inbox{}},
		{"herdr", cfg.Herdr.Session != ""},
		{"command", len(cfg.Notify.Command) > 0},
	} {
		// checkIMessage talks to Messages.app and can launch it on macOS; skip
		// it unless imessage is selected or checking all routes by default.
		if entry.route == "imessage" && explicitSelection {
			continue
		}
		if entry.configured && !present[entry.route] {
			present[entry.route] = true
			route := entry.route
			probes = append(probes, func() Readiness {
				return checkRoute(ctx, cfg, route, runtime.GOOS)
			})
		}
	}
	if cfg.Send.Via != "" || cfg.Send.To != "" {
		probes = append(probes, func() Readiness {
			_, failure := probeSend(ctx, cfg)
			result := Readiness{Route: "send/" + cfg.Send.Via, Ready: failure == nil, Reason: "ready"}
			if failure != nil {
				result.Reason = failure.Failure.Reason
			}
			return result
		})
	}
	results := make([]Readiness, len(probes))
	if len(probes) <= 1 {
		for i, probe := range probes {
			results[i] = probe()
		}
		return results
	}
	var wg sync.WaitGroup
	wg.Add(len(probes))
	for i, probe := range probes {
		go func() {
			defer wg.Done()
			results[i] = probe()
		}()
	}
	wg.Wait()
	return results
}

func isOneShotOrigin(origin string) bool {
	return strings.HasPrefix(origin, "flag:") || strings.HasPrefix(origin, "env:") || strings.HasPrefix(origin, "mcp:")
}

func checkNotifyStep(ctx context.Context, cfg config.Config, step config.NotifyStep, platform string) Readiness {
	cfg.Notify.Via = step.Via
	cfg.Notify.Steps = nil
	if step.Via == "apprise" {
		cfg.Apprise.Config, cfg.Apprise.Tag, cfg.Apprise.Format = step.Config, step.Tag, step.Format
	}
	if step.Via == "herdr" {
		cfg.Herdr.Session = step.Session
	}
	if step.Via == "pushover" {
		cfg.Pushover = step.Pushover
	}
	if step.Via == "inbox" {
		cfg.Inbox = step.Inbox
	}
	return checkRouteWithEnv(ctx, cfg, step.Via, platform, step.UrlsEnv)
}

func checkRoute(ctx context.Context, cfg config.Config, route, platform string) Readiness {
	return checkRouteWithEnv(ctx, cfg, route, platform, "")
}

func checkRouteWithEnv(ctx context.Context, cfg config.Config, route, platform, urlsEnv string) Readiness {
	result := Readiness{Route: route, Reason: "ready"}
	finish := func(reason string) Readiness { result.Reason = reason; result.Ready = reason == "ready"; return result }
	if ctx.Err() != nil {
		return finish("cancelled")
	}
	if route == "apprise" {
		if cfg.Apprise.Config != "" {
			if _, err := os.Stat(cfg.Apprise.Config); errors.Is(err, os.ErrNotExist) {
				return finish("missing_config")
			}
		}
		if urlsEnv != "" {
			value, ok := os.LookupEnv(urlsEnv)
			if !ok || value == "" {
				return finish("missing_urls")
			}
		}
	}
	var name string
	switch route {
	case "stderr":
		return finish("ready")
	case "shoutrrr":
		if urlsEnv == "" {
			urlsEnv = cfg.Shoutrrr.UrlsEnv
		}
		timeout, _ := time.ParseDuration(cfg.Timeout)
		// Router construction parses URLs without sending or connecting.
		sender, reason := shoutrrrRouter(urlsEnv, timeout)
		if reason != "" {
			return finish(reason)
		}
		_ = sender.Close()
		return finish("ready")
	case "pushover":
		// Credentials only; readiness never contacts Pushover.
		return finish(PushoverReadiness(cfg.Pushover))
	case "inbox":
		// URL and token env only; readiness never contacts Agent Inbox.
		return finish(InboxReadiness(cfg.Inbox))
	case "imessage":
		timeout, _ := time.ParseDuration(cfg.Timeout)
		return finish(checkIMessage(ctx, timeout, platform))
	case "command":
		if len(cfg.Notify.Command) == 0 {
			return finish("missing_command")
		}
		if _, err := exec.LookPath(cfg.Notify.Command[0]); err != nil {
			return finish("command_not_executable")
		}
		return finish("ready")
	case "desktop", "alert":
		switch platform {
		case "darwin":
			name = "osascript"
		case "linux":
			name = "notify-send"
		default:
			return finish("unsupported_platform")
		}
		if route == "desktop" {
			result.Provider = name
			if helper := desktopHelper(platform); helper != "" {
				name, result.Provider = helper, "tell-app"
			}
			if platform == "linux" {
				timeout, _ := time.ParseDuration(cfg.Timeout)
				if conn := gtkNotifications(ctx, timeout); conn != nil {
					_ = conn.Close()
					name, result.Provider = "", "gtk-notifications"
				}
			}
		}
	case "herdr":
		if cfg.Herdr.Session == "" {
			return finish("missing_target")
		}
		name = "herdr"
	case "apprise":
		name = "apprise"
	default:
		return finish("unsupported_route")
	}
	if _, err := exec.LookPath(name); name != "" && err != nil {
		return finish("missing_executable")
	}
	timeout, _ := time.ParseDuration(cfg.Timeout)
	if route == "alert" && platform == "linux" {
		if _, err := exec.LookPath("gdbus"); err != nil {
			return finish("missing_executable")
		}
		output := &probeOutput{}
		code, failure := process(ctx, timeout, route, "notify-send", []string{"--version"}, nil, nil, output, nil)
		if failure != nil || code != 0 || !notifySendSupportsActions(output.buffer.String()) {
			return finish("unsupported_provider_version")
		}
	}
	if route == "desktop" || route == "alert" {
		if result.Provider == "tell-app" {
			// Reading notification settings never prompts or posts.
			output := &probeOutput{}
			code, failure := process(ctx, timeout, route, name, []string{"status"}, nil, herdrEnv(), output, nil)
			result.Permission = "unknown"
			if status := strings.TrimSpace(output.buffer.String()); failure == nil && code == 0 && !output.overflow &&
				(status == "authorized" || status == "denied" || status == "not_determined" || status == "provisional") {
				result.Permission = status
			}
			if result.Permission == "denied" {
				return finish("permission_denied")
			}
		}
		result.Presence = desktopPresence(ctx, timeout, platform)
		if result.Presence == presenceLocked || result.Presence == presenceInactive {
			return finish("unattended")
		}
		return finish("ready")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	args := []string{"session", "list", "--json"}
	var env []string
	if route == "apprise" {
		args = []string{"--dry-run"}
		for _, option := range []struct{ flag, value string }{
			{"--config", cfg.Apprise.Config}, {"--tag", cfg.Apprise.Tag}, {"--input-format", cfg.Apprise.Format},
		} {
			if option.value != "" {
				args = append(args, option.flag, option.value)
			}
		}
		if urlsEnv != "" {
			value, _ := os.LookupEnv(urlsEnv)
			env = replaceEnvironment(os.Environ(), "APPRISE_URLS", value)
			ctx = withAllowedChildEnv(ctx, "APPRISE_URLS")
		} else if cfg.Apprise.Tag != "" {
			env = removeEnvironment(os.Environ(), "APPRISE_URLS")
		}
	}
	cmd := exec.CommandContext(ctx, name, args...)
	if route == "herdr" {
		env = herdrEnv()
	}
	cmd.Env = env
	cmd.Env = childEnv(ctx, cmd.Env)
	cmd.WaitDelay = 100 * time.Millisecond
	output := &probeOutput{}
	cmd.Stdout = output // stderr is discarded; stdin receives EOF.
	err := cmd.Run()
	if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return finish("timeout")
		}
		return finish("cancelled")
	}
	if output.overflow {
		return finish("invalid_response")
	}
	if route == "apprise" {
		count := len(appriseEntry.FindAll(output.buffer.Bytes(), -1))
		result.Services = &count
		if err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) && exit.ExitCode() == 3 {
				return finish("no_services")
			}
			return finish("probe_failed")
		}
		if count == 0 {
			return finish("no_services")
		}
		return finish("ready")
	}
	if err != nil {
		return finish("probe_failed")
	}
	var listing struct {
		Sessions *[]struct {
			Name    string `json:"name"`
			Running bool   `json:"running"`
		} `json:"sessions"`
	}
	if json.Unmarshal(output.buffer.Bytes(), &listing) != nil || listing.Sessions == nil {
		return finish("invalid_response")
	}
	for _, session := range *listing.Sessions {
		if session.Name == cfg.Herdr.Session && session.Running {
			return finish("ready")
		}
	}
	return finish("session_not_running")
}

// Apprise dry-run prints numbered URLs, followed by indented metadata. Retain
// only their count; neither the URLs nor metadata escape this package.
var appriseEntry = regexp.MustCompile(`(?m)^ *[0-9]+\. \S+`)

// Bound captured output while continuing to drain the subprocess pipe.
type probeOutput struct {
	buffer   bytes.Buffer // Named field: embedding would promote ReadFrom and bypass Write.
	overflow bool
}

func (b *probeOutput) Write(p []byte) (int, error) {
	n := len(p)
	const limit = 1024 * 1024
	if len(p) > limit-b.buffer.Len() {
		p = p[:limit-b.buffer.Len()]
		b.overflow = true
	}
	_, _ = b.buffer.Write(p)
	return n, nil
}

func herdrEnv() []string {
	env := []string{}
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "HERDR_") && !strings.HasPrefix(entry, "HC_") {
			env = append(env, entry)
		}
	}
	return env
}

// notifySendSupportsActions reports whether `notify-send --version` names
// libnotify 0.7.10 or newer, which added --action and --wait.
func notifySendSupportsActions(version string) bool {
	match := notifySendVersion.FindStringSubmatch(version)
	if match == nil {
		return false
	}
	var parts [3]int
	for i := range parts {
		parts[i], _ = strconv.Atoi(match[i+1])
	}
	return parts[0] > 0 || parts[1] > 7 || (parts[1] == 7 && parts[2] >= 10)
}

var notifySendVersion = regexp.MustCompile(`\b([0-9]+)\.([0-9]+)\.([0-9]+)\b`)
