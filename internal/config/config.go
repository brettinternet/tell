// Package config resolves settings without executing providers or creating state.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// BuildOpts contains metadata injected at link time.
type BuildOpts struct {
	Version, Commit, BuildTime string
}

// Value is an invocation override with its origin (flag or environment variable).
type Value struct {
	Text, Source string
}

// Input supplies invocation context. Nil selectors are absent, not empty.
// UserConfigDir is the base directory containing the tell directory. Paths are never shell-expanded.
type Input struct {
	CWD, UserConfigDir string
	Project, File      *string
	Overrides          map[string]Value
}

type Secrets struct {
	Policy string `json:"policy"`
}

type Apprise struct {
	Config string `json:"config,omitempty"`
	Tag    string `json:"tag,omitempty"`
	Format string `json:"format,omitempty"`
}

type Herdr struct {
	Session string `json:"session,omitempty"`
}

// Shoutrrr names the environment variable holding service URLs; the URLs are
// credentials and never appear in configuration.
type Shoutrrr struct {
	UrlsEnv string `json:"urls_env,omitempty"`
}

// IMessage holds the personal recipient handle: an E.164 phone number or an Apple ID email.
type IMessage struct {
	To string `json:"to,omitempty"`
}

type Send struct {
	Via  string `json:"via,omitempty"`
	To   string `json:"to,omitempty"`
	From string `json:"from"`
}

type MCP struct {
	AgentTargets bool `json:"agent_targets"`
}

// Config is the effective snapshot. Provider files are referenced, never parsed.
// Origins tracks the winning source of each setting, including built-in defaults.
type Config struct {
	Project  string            `json:"project"`
	Timeout  string            `json:"timeout"`
	Notify   Notify            `json:"notify"`
	Secrets  Secrets           `json:"secrets"`
	Apprise  Apprise           `json:"apprise"`
	Herdr    Herdr             `json:"herdr"`
	Shoutrrr Shoutrrr          `json:"shoutrrr"`
	IMessage IMessage          `json:"imessage"`
	Pushover Pushover          `json:"pushover"`
	Inbox    Inbox             `json:"inbox"`
	Send     Send              `json:"send"`
	MCP      MCP               `json:"mcp"`
	Listen   Listen            `json:"listen"`
	Open     Open              `json:"open"`
	Sources  []string          `json:"sources"`
	Origins  map[string]string `json:"origins"`
}

// Load merges user, shared-project, repository-personal, then invocation
// settings. File replaces automatic file sources, not invocation overrides.
func Load(input Input) (Config, error) {
	project, err := ProjectDir(input)
	if err != nil {
		return Config{}, err
	}
	cfg := Config{
		Project: project, Timeout: "10s", Notify: Notify{Via: "stderr"}, Secrets: Secrets{Policy: "redact"}, Send: Send{From: "tell-automation"},
		Sources: []string{}, Origins: map[string]string{},
	}
	for key := range cfg.Values() {
		cfg.Origins[key] = "default"
	}
	if input.File != nil {
		if strings.TrimSpace(*input.File) == "" {
			return Config{}, errors.New("config path must not be empty")
		}
		if err := cfg.applyFile(resolvePath(input.CWD, *input.File), false, false); err != nil {
			return Config{}, err
		}
	} else {
		if input.UserConfigDir != "" {
			if !filepath.IsAbs(input.UserConfigDir) {
				return Config{}, errors.New("user config directory must be absolute")
			}
			if err := cfg.applyFile(filepath.Join(input.UserConfigDir, "tell", "config.yaml"), true, false); err != nil {
				return Config{}, err
			}
		}
		if err := cfg.applyFile(filepath.Join(project, "tell.yaml"), true, true); err != nil {
			return Config{}, err
		}
		gitDir, err := gitCommonDir(project)
		if err != nil {
			return Config{}, err
		}
		if gitDir != "" {
			if err := cfg.applyFile(filepath.Join(gitDir, "tell.yaml"), true, false); err != nil {
				return Config{}, err
			}
		}
	}
	// Validate the merged file snapshot before one-shot selectors can disable a
	// cascade; invalid file-level fallback settings are still configuration errors.
	if err := validateNotify(cfg, false); err != nil {
		return Config{}, err
	}
	// Invocation flags select outbound sends; dormant listener routes validate
	// against configured defaults rather than those one-shot selectors.
	listenerCfg := cfg
	for key, value := range input.Overrides {
		if key == "secrets.policy" || key == "notify.command" || key == "notify.desktop.on_click" || key == "listen" || strings.HasPrefix(key, "listen.") || key == "open" || strings.HasPrefix(key, "open.") {
			return Config{}, fmt.Errorf("%s is settable only in personal config files", key)
		}
		if err := cfg.apply(key, value.Text, input.CWD, value.Source); err != nil {
			return Config{}, fmt.Errorf("%s: %w", strings.TrimPrefix(strings.TrimPrefix(value.Source, "flag:"), "env:"), err)
		}
		outboundSelectorFlag := strings.HasPrefix(value.Source, "flag:") && (key == "notify.via" || key == "send.via" || key == "send.to")
		if !outboundSelectorFlag {
			if err := listenerCfg.apply(key, value.Text, input.CWD, value.Source); err != nil {
				return Config{}, fmt.Errorf("%s: %w", strings.TrimPrefix(strings.TrimPrefix(value.Source, "flag:"), "env:"), err)
			}
		}
	}
	if cfg.Listen.Slack != nil && cfg.Listen.Slack.AppTokenEnv == "" {
		return Config{}, errors.New("listen.slack.app_token_env is required")
	}
	if cfg.Listen.GitHub != nil {
		if cfg.Listen.GitHub.SecretEnv == "" {
			return Config{}, errors.New("listen.github.secret_env is required")
		}
		if len(cfg.Listen.GitHub.RepositoryIDs) == 0 {
			return Config{}, errors.New("listen.github.repository_ids must contain at least one positive integer")
		}
		if cfg.Listen.HTTP == nil {
			cfg.Listen.HTTP = &HTTP{Addr: defaultListenHTTPAddr}
		}
	}
	if cfg.Listen.Pushover != nil {
		if cfg.Listen.Pushover.CallbackSecretEnv == "" {
			return Config{}, errors.New("listen.pushover.callback_secret_env is required")
		}
		if cfg.Listen.HTTP == nil {
			cfg.Listen.HTTP = &HTTP{Addr: defaultListenHTTPAddr}
		}
	}
	if cfg.Listen.HTTP != nil {
		if cfg.Listen.HTTP.Addr == "" {
			cfg.Listen.HTTP.Addr = defaultListenHTTPAddr
		}
		if err := validateListenHTTPAddr(cfg.Listen.HTTP.Addr); err != nil {
			return Config{}, err
		}
	}
	if err := validateNotify(cfg, true); err != nil {
		return Config{}, err
	}
	if err := validateRoutes(listenerCfg); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// Values returns non-secret settings for config inspection, never raw command argv.
func (cfg Config) Values() map[string]string {
	command, onClick := "", ""
	if len(cfg.Notify.Command) > 0 {
		command = "[configured]"
	}
	if len(cfg.Notify.DesktopOnClick) > 0 {
		onClick = "[configured]"
	}
	via := cfg.Notify.Via
	if len(cfg.Notify.Steps) > 0 {
		encoded, _ := json.Marshal(cfg.Notify.Steps)
		via = string(encoded)
	}
	fallbackOn := strings.Join(cfg.Notify.FallbackOn, ",")
	fallbackNotice := cfg.Notify.FallbackNotice
	if cfg.Notify.cascades() {
		if fallbackOn == "" {
			fallbackOn = "not_sent"
		}
		if fallbackNotice == "" {
			fallbackNotice = "none"
		}
	}
	values := map[string]string{
		"timeout": cfg.Timeout, "notify.via": via, "notify.fallback_on": fallbackOn,
		"notify.fallback_notice": fallbackNotice, "notify.command": command, "notify.desktop.on_click": onClick,
		"apprise.config": cfg.Apprise.Config, "apprise.tag": cfg.Apprise.Tag,
		"apprise.format": cfg.Apprise.Format, "herdr.session": cfg.Herdr.Session,
		"shoutrrr.urls_env":  cfg.Shoutrrr.UrlsEnv,
		"imessage.to":        cfg.IMessage.To,
		"pushover.token_env": cfg.Pushover.TokenEnv, "pushover.user_env": cfg.Pushover.UserEnv,
		"pushover.priority": cfg.Pushover.Priority, "pushover.retry": cfg.Pushover.Retry,
		"pushover.expire": cfg.Pushover.Expire, "pushover.device": cfg.Pushover.Device,
		"inbox.url": cfg.Inbox.URL, "inbox.url_env": cfg.Inbox.URLEnv,
		"inbox.token_env": cfg.Inbox.TokenEnv, "inbox.machine": cfg.Inbox.Machine,
		"inbox.urgency": cfg.Inbox.Urgency,
		"send.via":      cfg.Send.Via, "send.to": cfg.Send.To, "send.from": cfg.Send.From, "secrets.policy": cfg.Secrets.Policy,
		"mcp.agent_targets":                   fmt.Sprint(cfg.MCP.AgentTargets),
		"listen.slack.app_token_env":          cfg.SlackTokenEnv(),
		"listen.github.secret_env":            cfg.GitHubSecretEnv(),
		"listen.github.repository_ids":        repositoryIDs(cfg.Listen.GitHub),
		"listen.pushover.callback_secret_env": cfg.PushoverCallbackSecretEnv(),
		"listen.http.addr":                    cfg.HTTPAddr(),
		"listen.routes":                       strconv.Itoa(len(cfg.Listen.Routes)),
		"open.default_browser":                cfg.Open.DefaultBrowser,
		"open.default_user_data_dir":          cfg.Open.DefaultUserDataDir,
		"open.default_profile":                cfg.Open.DefaultProfile,
		"open.herdr.app":                      cfg.Open.Herdr.App,
		"open.herdr.focus_host":               cfg.Open.Herdr.FocusHost,
		"open.herdr.session":                  cfg.Open.Herdr.Session,
		"open.herdr.machines":                 strings.Join(cfg.Open.Herdr.Machines, ","),
		"open.slack_teams":                    strconv.Itoa(len(cfg.Open.SlackTeams)),
		"open.rules":                          strconv.Itoa(len(cfg.Open.Rules)),
	}
	for _, level := range NotifyLevels {
		if level == "normal" {
			continue
		}
		values["notify.levels."+level] = ""
		if route, ok := cfg.Notify.Levels[level]; ok {
			encoded, _ := json.Marshal(route)
			values["notify.levels."+level] = strings.Trim(string(encoded), `"`)
		}
	}
	return values
}

func (cfg *Config) apply(key, value, base, source string) error {
	if strings.TrimSpace(value) == "" && key != "send.to" {
		return fmt.Errorf("%s must not be empty", key)
	}
	// Terminal control bytes and NUL have no role in these settings.
	if strings.ContainsAny(value, "\x00\x1b\r\n") {
		return fmt.Errorf("%s contains control characters", key)
	}
	switch key {
	case "listen":
	// Presence marker ensures even an empty shared block is rejected.
	case "listen.slack":
		if cfg.Listen.Slack == nil {
			cfg.Listen.Slack = &Slack{}
		}
	case "listen.github":
		if cfg.Listen.GitHub == nil {
			cfg.Listen.GitHub = &GitHub{}
		}
	case "listen.github.secret_env":
		if !environmentName.MatchString(value) {
			return errors.New("listen.github.secret_env must be an environment variable name")
		}
		if cfg.Listen.GitHub == nil {
			cfg.Listen.GitHub = &GitHub{}
		}
		cfg.Listen.GitHub.SecretEnv = value
	case "listen.pushover":
		if cfg.Listen.Pushover == nil {
			cfg.Listen.Pushover = &ListenPushover{}
		}
	case "listen.pushover.callback_secret_env":
		if !environmentName.MatchString(value) {
			return errors.New("listen.pushover.callback_secret_env must be an environment variable name")
		}
		if cfg.Listen.Pushover == nil {
			cfg.Listen.Pushover = &ListenPushover{}
		}
		cfg.Listen.Pushover.CallbackSecretEnv = value
	case "listen.http":
		if cfg.Listen.HTTP == nil {
			cfg.Listen.HTTP = &HTTP{Addr: defaultListenHTTPAddr}
		}
	case "listen.http.addr":
		if err := validateListenHTTPAddr(value); err != nil {
			return err
		}
		if cfg.Listen.HTTP == nil {
			cfg.Listen.HTTP = &HTTP{Addr: defaultListenHTTPAddr}
		}
		cfg.Listen.HTTP.Addr = value
	case "listen.slack.app_token_env":
		if !environmentName.MatchString(value) {
			return errors.New("listen.slack.app_token_env must be an environment variable name")
		}
		if cfg.Listen.Slack == nil {
			cfg.Listen.Slack = &Slack{}
		}
		cfg.Listen.Slack.AppTokenEnv = value
	case "secrets.policy":
		if value != "redact" && value != "reject" {
			return errors.New("secrets.policy must be redact or reject" + DidYouMean(value, "redact", "reject"))
		}
		cfg.Secrets.Policy = value
	case "timeout":
		duration, err := time.ParseDuration(value)
		if err != nil || duration <= 0 {
			return errors.New("timeout must be a positive Go duration, such as 10s")
		}
		cfg.Timeout = value
	case "notify.via":
		switch value {
		case "stderr", "desktop", "alert", "apprise", "shoutrrr", "imessage", "pushover", "inbox", "herdr", "command":
			cfg.Notify.Via = value
			cfg.Notify.Steps = nil
			// A single route replaces any lower cascade with its fallback settings,
			// unless notify.levels still carries a cascade; settings from the same
			// file stay and fail validation.
			if !cfg.Notify.cascades() {
				if cfg.Origins["notify.fallback_on"] != source {
					cfg.Notify.FallbackOn, cfg.Notify.FallbackOnSet = nil, false
					cfg.Origins["notify.fallback_on"] = "default"
				}
				if cfg.Origins["notify.fallback_notice"] != source {
					cfg.Notify.FallbackNotice, cfg.Notify.NoticeSet = "", false
					cfg.Origins["notify.fallback_notice"] = "default"
				}
			}
		default:
			return errors.New("notify.via must be stderr, desktop, alert, apprise, shoutrrr, imessage, pushover, inbox, herdr, command, or an ordered route list" + DidYouMean(value, notifyRoutes...))
		}
	case "notify.fallback_notice":
		if value != "none" && value != "title" {
			return errors.New("notify.fallback_notice must be none or title" + DidYouMean(value, "none", "title"))
		}
		cfg.Notify.FallbackNotice = value
		cfg.Notify.NoticeSet = true
	case "apprise.config":
		if strings.Contains(value, "://") {
			return errors.New("apprise.config must be a local path, not a URL")
		}
		cfg.Apprise.Config = resolvePath(base, value)
	case "apprise.tag":
		cfg.Apprise.Tag = value
	case "apprise.format":
		switch value {
		case "text", "markdown", "html":
			cfg.Apprise.Format = value
		default:
			return errors.New("apprise.format must be text, markdown, or html" + DidYouMean(value, "text", "markdown", "html"))
		}
	case "shoutrrr.urls_env":
		if !environmentName.MatchString(value) {
			return errors.New("shoutrrr.urls_env must be an environment variable name")
		}
		cfg.Shoutrrr.UrlsEnv = value
	case "imessage.to":
		if !ValidIMessageHandle(value) {
			return errors.New("imessage.to must be an E.164 phone number, such as +15551234567, or an email address")
		}
		cfg.IMessage.To = value
	case "pushover.token_env", "pushover.user_env", "pushover.priority", "pushover.retry", "pushover.expire", "pushover.device":
		if err := applyPushoverOption(&cfg.Pushover, strings.TrimPrefix(key, "pushover."), value); err != nil {
			return err
		}
	case "inbox.url", "inbox.url_env", "inbox.token_env", "inbox.machine", "inbox.urgency":
		if err := applyInboxOption(&cfg.Inbox, strings.TrimPrefix(key, "inbox."), value); err != nil {
			return err
		}
	case "herdr.session":
		cfg.Herdr.Session = value
	case "send.via":
		if value != "hcom" && value != "herdr" {
			return errors.New("send.via must be hcom or herdr" + DidYouMean(value, "hcom", "herdr"))
		}
		cfg.Send.Via = value
	case "send.to":
		cfg.Send.To = value
	case "send.from":
		if !ValidIdentity(value) {
			return errors.New("send.from must be a simple identifier (letters, digits, underscores, hyphens; at most 64 bytes)")
		}
		cfg.Send.From = value
	case "mcp.agent_targets":
		targets, err := strconv.ParseBool(value)
		if err != nil {
			return errors.New("mcp.agent_targets must be true or false")
		}
		cfg.MCP.AgentTargets = targets
	case "open.default_browser":
		if err := validateOpenBrowser(value, key); err != nil {
			return err
		}
		cfg.Open.DefaultBrowser = value
	case "open.default_user_data_dir":
		if err := validateOpenFlagValue(value, key); err != nil {
			return err
		}
		cfg.Open.DefaultUserDataDir = value
	case "open.default_profile":
		if err := validateOpenFlagValue(value, key); err != nil {
			return err
		}
		cfg.Open.DefaultProfile = value
	case "open.herdr.app":
		if !bundleIDPattern.MatchString(value) {
			return errors.New("open.herdr.app must be a macOS bundle identifier")
		}
		cfg.Open.Herdr.App = value
	case "open.herdr.focus_host":
		if err := validateHostname(value, false); err != nil {
			return fmt.Errorf("open.herdr.focus_host: %w", err)
		}
		cfg.Open.Herdr.FocusHost = strings.ToLower(strings.TrimSpace(value))
	case "open.herdr.session":
		cfg.Open.Herdr.Session = value
	default:
		return fmt.Errorf("unknown setting %q", key)
	}
	cfg.Origins[key] = source
	return nil
}

func (cfg *Config) applyFile(path string, optional, shared bool) error {
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	info, err := os.Stat(path)
	if optional && errors.Is(err, os.ErrNotExist) {
		// Dangling symlinks are broken configuration, not absent optional files.
		if _, linkErr := os.Lstat(path); errors.Is(linkErr, os.ErrNotExist) {
			return nil
		}
	}
	if err != nil {
		return fmt.Errorf("config %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("config %s: must be a regular file", path)
	}
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("config %s: %w", path, err)
	}
	defer file.Close()
	const maxSize = 1024 * 1024
	data, err := io.ReadAll(io.LimitReader(file, maxSize+1))
	if err != nil {
		return fmt.Errorf("config %s: %w", path, err)
	}
	if len(data) > maxSize {
		return fmt.Errorf("config %s: exceeds 1 MiB", path)
	}
	values, err := parse(data)
	if err != nil {
		return fmt.Errorf("config %s: %w", path, err)
	}
	for _, value := range values {
		if shared && !sharedAllowedKeys[value.key] {
			return sharedKeyError(path, value)
		}
		if value.key == "notify.command" {
			cfg.Notify.Command = value.argv
			cfg.Origins[value.key] = path
			continue
		}
		if value.key == "notify.desktop.on_click" {
			cfg.Notify.DesktopOnClick = value.argv
			cfg.Origins[value.key] = path
			continue
		}
		if value.key == "notify.via" && value.steps != nil {
			steps := resolveNotifySteps(value.steps, filepath.Dir(path))
			cfg.Notify.Steps = steps
			cfg.Notify.Via = steps[0].Via
			cfg.Origins[value.key] = path
			continue
		}
		if value.key == "notify.levels" {
			for level, route := range value.levels {
				route.Steps = resolveNotifySteps(route.Steps, filepath.Dir(path))
				if cfg.Notify.Levels == nil {
					cfg.Notify.Levels = map[string]NotifyLevel{}
				}
				cfg.Notify.Levels[level] = route
				cfg.Origins["notify.levels."+level] = path
			}
			continue
		}
		if value.key == "notify.fallback_on" {
			cfg.Notify.FallbackOn = append([]string{}, value.strings...)
			cfg.Notify.FallbackOnSet = true
			cfg.Origins[value.key] = path
			continue
		}
		if value.key == "listen.routes" {
			cfg.Listen.Routes = append([]Route{}, value.routes...)
			cfg.Origins[value.key] = path
			continue
		}
		if value.key == "listen.github.repository_ids" {
			if cfg.Listen.GitHub == nil {
				cfg.Listen.GitHub = &GitHub{}
			}
			cfg.Listen.GitHub.RepositoryIDs = append([]int64{}, value.repoIDs...)
			cfg.Origins[value.key] = path
			continue
		}
		if value.key == "open.slack_teams" {
			if cfg.Open.SlackTeams == nil {
				cfg.Open.SlackTeams = map[string]string{}
			}
			for ws, teamID := range value.slackTeams {
				cfg.Open.SlackTeams[ws] = teamID
			}
			cfg.Origins[value.key] = path
			continue
		}
		if value.key == "open.herdr.machines" {
			cfg.Open.Herdr.Machines = append([]string{}, value.strings...)
			cfg.Origins[value.key] = path
			continue
		}
		if value.key == "open.rules" {
			cfg.Open.Rules = append([]OpenRule{}, value.openRules...)
			cfg.Origins[value.key] = path
			continue
		}
		if err := cfg.apply(value.key, value.text, filepath.Dir(path), path); err != nil {
			return fmt.Errorf("config %s:%d: %w", path, value.line, err)
		}
	}
	cfg.Sources = append(cfg.Sources, path)
	return nil
}

// sharedAllowedKeys is the explicit fail-closed allowlist of keys permitted in
// shared tell.yaml (besides version, which is validated during YAML parsing).
// Every other key is rejected as personal-only.
var sharedAllowedKeys = map[string]bool{
	"timeout":        true,
	"apprise.tag":    true,
	"apprise.format": true,
}

func sharedKeyError(path string, value fileValue) error {
	if strings.HasPrefix(value.key, "listen") {
		return fmt.Errorf("config %s:%d: listen is personal configuration; use user config, .git/tell.yaml, or --config", path, value.line)
	}
	if strings.HasPrefix(value.key, "open") {
		return fmt.Errorf("config %s:%d: open is personal configuration; use user config, .git/tell.yaml, or --config", path, value.line)
	}
	switch value.key {
	case "secrets.policy", "notify.command", "notify.desktop.on_click":
		return fmt.Errorf("config %s:%d: %s is personal policy; set it in user config, .git/tell.yaml, or --config instead of shared tell.yaml", path, value.line, value.key)
	case "notify.via", "notify.fallback_on", "notify.fallback_notice", "apprise.config", "herdr.session", "shoutrrr.urls_env", "imessage.to", "send.via", "send.to", "send.from", "mcp.agent_targets":
		return fmt.Errorf("config %s:%d: %s is personal routing; set it in user config, .git/tell.yaml, --config, environment, or flags instead of shared tell.yaml", path, value.line, value.key)
	default:
		return fmt.Errorf("config %s:%d: %s is personal routing; set it in user config, .git/tell.yaml, or --config instead of shared tell.yaml", path, value.line, value.key)
	}
}
