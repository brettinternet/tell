package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"

	"github.com/brettinternet/tell/internal/delivery"
	urfave "github.com/urfave/cli/v3"
)

type doctorReport struct {
	SchemaVersion int                  `json:"schema_version"`
	Selected      string               `json:"selected"`
	SelectedSend  string               `json:"selected_send,omitempty"`
	Ready         bool                 `json:"ready"`
	Cascade       bool                 `json:"cascade,omitempty"`
	Steps         []delivery.Readiness `json:"steps"`
	Routes        []delivery.Readiness `json:"routes"`
}

func (*doctorReport) Error() string { return "route readiness report" }

func doctor(ctx context.Context, cmd *urfave.Command) error {
	if err := noArgs(cmd); err != nil {
		return err
	}
	cfg, err := loadSettings(cmd)
	if err != nil {
		return err
	}
	if message := selectLevel(cmd, &cfg); message != "" {
		return &failure{Code: "usage", Message: message, usage: true}
	}
	if cmd.IsSet("level") {
		cfg.Notify.LevelSelected = true
	}
	routes := delivery.Doctor(ctx, cfg)
	stepCount := len(cfg.Notify.Steps)
	if stepCount == 0 {
		stepCount = 1
	}
	stepCount = min(stepCount, len(routes))
	steps := append([]delivery.Readiness(nil), routes[:stepCount]...)
	ready := false
	for _, step := range steps {
		ready = ready || step.Ready
	}
	selectedSend := ""
	if cfg.Send.Via != "" || cfg.Send.To != "" {
		selectedSend = "send/" + cfg.Send.Via
		ready = ready && routes[len(routes)-1].Ready
	}
	if cfg.Listen.Slack != nil {
		inbound := delivery.Readiness{Route: "listen/slack", Ready: os.Getenv(cfg.SlackTokenEnv()) != "", Reason: "local_config_only"}
		if !inbound.Ready {
			inbound.Reason = "missing_listener_credential"
		}
		routes = append(routes, inbound)
	}
	if cfg.Listen.GitHub != nil {
		inbound := delivery.Readiness{Route: "listen/github", Ready: os.Getenv(cfg.GitHubSecretEnv()) != "", Reason: "local_config_only"}
		if !inbound.Ready {
			inbound.Reason = "missing_listener_credential"
		}
		routes = append(routes, inbound)
	}
	if cfg.Listen.Pushover != nil {
		inbound := delivery.Readiness{Route: "listen/pushover", Ready: os.Getenv(cfg.PushoverCallbackSecretEnv()) != "", Reason: "local_config_only"}
		if !inbound.Ready {
			inbound.Reason = "missing_listener_credential"
		}
		routes = append(routes, inbound)
	}
	return &doctorReport{SchemaVersion: 1, Selected: cfg.Notify.Via, SelectedSend: selectedSend, Ready: ready, Cascade: len(cfg.Notify.Steps) > 0, Steps: steps, Routes: routes}
}

// humanReason adds CLI-only guidance without changing structured provider results.
// Route and reason select fixed text; never include provider output or settings.
func humanReason(route, reason, fallback string) string {
	switch reason {
	case "missing_route":
		return "choose send.via in personal config, --send-via, or TELL_SEND_VIA (hcom or herdr)"
	case "missing_target":
		if strings.HasPrefix(route, "send/") {
			return "no unique recipient is available; set send.to in personal config, --to, or TELL_SEND_TO to one existing agent"
		}
		fallthrough
	case "missing_session":
		return "choose an explicit Herdr session with herdr.session in personal config, --herdr-session, or TELL_HERDR_SESSION"
	case "missing_executable":
		name := strings.TrimPrefix(route, "send/")
		if name == "imessage" {
			name = "osascript"
		}
		if name == "desktop" || name == "alert" {
			name = "notify-send"
			if runtime.GOOS == "darwin" {
				name = "osascript"
			} else if route == "alert" {
				name = "notify-send or gdbus"
			}
		}
		if name == "command" {
			return "the notify.command executable was not found; check its path in personal config"
		}
		return name + " was not found on PATH; install it or choose another route"
	}
	if fallback != "" {
		return fallback
	}
	switch reason {
	case "missing_listener_credential":
		switch route {
		case "listen/github":
			return "set the configured listen.github.secret_env variable; readiness is local only, not authentication"
		case "listen/pushover":
			return "set the configured listen.pushover.callback_secret_env variable; readiness is local only, not authentication"
		default:
			return "set the configured listen.slack.app_token_env variable; readiness is local only, not authentication"
		}
	case "missing_command":
		return "set notify.command to an executable and arguments in personal config"
	case "command_not_executable":
		return "notify.command cannot be executed; check its path and permissions in personal config"
	case "unattended":
		if route == "alert" {
			return "nobody can acknowledge an alert now; notify skips alert without waiting and a cascade moves to its next step"
		}
		return "nobody can see desktop notifications now; notify skips desktop and a cascade moves to its next step"
	case "unsupported_platform":
		if route == "imessage" {
			return "iMessage requires macOS with Messages; choose another route"
		}
		if route == "alert" {
			return "alerts require macOS or Linux; choose another route"
		}
		return "desktop notifications require macOS or Linux; choose another route"
	case "unsupported_provider_version":
		return "alerts need notify-send from libnotify 0.7.10 or newer for --action and --wait; upgrade it or choose another route"
	case "automation_denied":
		return "allow this terminal to control Messages in System Settings > Privacy & Security > Automation"
	case "no_account":
		return "sign in to iMessage in Messages and enable the account"
	case "unsupported_route":
		return "this route is not supported; choose another route"
	case "cancelled":
		return "readiness check was cancelled; run tell doctor again"
	case "timeout":
		return "readiness check timed out; check the provider or increase --timeout"
	case "invalid_response":
		return "the provider returned an invalid readiness response; check its version and setup"
	case "no_services":
		return "Apprise matched no services; check its provider config and apprise.tag"
	case "missing_config":
		return "the configured Apprise config file was not found; choose an available file or another route"
	case "missing_urls":
		if route == "shoutrrr" {
			return "the configured Shoutrrr URLs environment variable is unset or empty; set it or choose another route"
		}
		return "the configured Apprise URLs environment variable is unset or empty; set it or choose another route"
	case "missing_url":
		return "the configured inbox.url_env environment variable is unset or empty; set it or choose another route"
	case "invalid_url":
		return "inbox.url (or inbox.url_env) must be an absolute http or https URL without credentials, query, or fragment"
	case "missing_credentials":
		if route == "inbox" {
			return "set the variable named by inbox.token_env; readiness is local only, not authentication"
		}
		return "set the variables named by pushover.token_env and pushover.user_env; readiness is local only, not authentication"
	case "invalid_credentials":
		if route == "inbox" {
			return "the variable named by inbox.token_env contains invalid control characters"
		}
		return "the Pushover token or user key variable is not a 30-character key; check the variables named by pushover.token_env and pushover.user_env"
	case "invalid_config":
		if route == "shoutrrr" {
			return "the Shoutrrr URLs could not be parsed or name an unknown service; check the variable's value"
		}
		if route == "inbox" {
			return "check inbox.url (or inbox.url_env) and inbox.token_env in personal config"
		}
		return "readiness check did not succeed; check the provider setup"
	case "probe_failed", "provider_failure":
		return "the provider readiness check failed; check its setup"
	case "session_not_running":
		return "the selected Herdr session is not running; start it or select a running session with --herdr-session"
	case "invalid_target":
		return "set send.to (--to or TELL_SEND_TO) to one exact recipient without selectors or @"
	case "busy":
		return "the agent is not idle or done; wait for it to finish before sending"
	case "blocked":
		return "the agent is blocked; resolve its blocker before sending"
	case "permission_denied":
		return "allow Tell in System Settings > Notifications, or remove ~/Applications/Tell.app to use osascript"
	case "start_failed":
		return "the provider executable could not start; check its permissions and setup"
	default:
		return "readiness check did not succeed; check the provider setup"
	}
}

func readinessIn(route delivery.Readiness, steps []delivery.Readiness) bool {
	for _, step := range steps {
		if route.Route == step.Route && route.Label == step.Label {
			return true
		}
	}
	return false
}

func (r *doctorReport) render(root *urfave.Command, args []string, out, errOut io.Writer) int {
	var err error
	if jsonRequested(root, args) {
		err = json.NewEncoder(out).Encode(r)
	} else {
		style := newOutputStyle(out, boolRequested(root, args, "no-color"))
		for _, route := range r.Routes {
			selected := ""
			if route.Route == r.Selected || route.Route == r.SelectedSend || readinessIn(route, r.Steps) {
				selected = " (selected)"
			}
			count := ""
			if strings.HasPrefix(route.Route, "listen/") {
				count = "; local configuration only, not authentication"
			}
			if route.Services != nil {
				count = fmt.Sprintf("; services: %d", *route.Services)
			}
			if route.Presence != "" {
				count = "; presence: " + route.Presence
			}
			if route.Provider != "" {
				count += "; provider: " + route.Provider
			}
			if route.Permission != "" {
				count += "; permission: " + route.Permission
			}
			routeName := route.Route
			if route.Label != "" {
				routeName = route.Label
			}
			label := routeName + selected + ":"
			if selected != "" {
				label = style.bold(label)
			}
			status := style.success("ready")
			if !route.Ready {
				status = "not ready"
				if r.Cascade && readinessIn(route, r.Steps) {
					status = "unavailable here"
				} else if selected != "" {
					status = style.failure(status)
				}
			}
			if _, err = fmt.Fprintf(out, "%s %s%s\n", label, status, count); err != nil {
				break
			}
			if !route.Ready {
				if _, err = fmt.Fprintf(out, "  %s\n", humanReason(route.Route, route.Reason, "")); err != nil {
					break
				}
			}
		}
	}
	if err != nil {
		style := newOutputStyle(errOut, jsonRequested(root, args) || boolRequested(root, args, "no-color"))
		fmt.Fprintf(errOut, "%s could not write readiness report\n", style.failure("tell:"))
		return 1
	}
	if !r.Ready {
		return 1
	}
	return 0
}
