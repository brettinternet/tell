// Package config resolves settings without executing providers or creating state.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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

type Notify struct {
	Via            string       `json:"-"`
	Steps          []NotifyStep `json:"-"`
	FallbackOn     []string     `json:"fallback_on,omitempty"`
	FallbackNotice string       `json:"fallback_notice,omitempty"`
	FallbackOnSet  bool         `json:"-"`
	NoticeSet      bool         `json:"-"`
	// Command is trusted personal argv, never exposed in inspection output.
	Command []string `json:"-"`
	// DesktopOnClick is trusted personal argv run when a macOS desktop
	// notification is clicked, replacing the default origin focus.
	DesktopOnClick []string `json:"-"`
	// Levels maps low, high, and critical to a route or cascade; normal is Via.
	Levels map[string]NotifyLevel `json:"-"`
}

// NotifyLevels are the urgency levels a caller may state, least urgent first.
var NotifyLevels = []string{"low", "normal", "high", "critical"}

// NotifyLevel is one level's route or cascade, in the same form as notify.via.
type NotifyLevel struct {
	Via   string
	Steps []NotifyStep
}

func (l NotifyLevel) MarshalJSON() ([]byte, error) {
	if len(l.Steps) > 0 {
		return json.Marshal(l.Steps)
	}
	return json.Marshal(l.Via)
}

func (l *NotifyLevel) UnmarshalJSON(data []byte) error {
	var level NotifyLevel
	if err := json.Unmarshal(data, &level.Via); err == nil {
		*l = level
		return nil
	}
	if err := json.Unmarshal(data, &level.Steps); err != nil {
		return err
	}
	if len(level.Steps) > 0 {
		level.Via = level.Steps[0].Via
	}
	*l = level
	return nil
}

// SelectLevel routes one notification by urgency. A one-shot route override
// wins, then notify.levels[level], then notify.via.
func (cfg *Config) SelectLevel(level string) error {
	if !slices.Contains(NotifyLevels, level) {
		return errors.New("level must be low, normal, high, or critical")
	}
	route, ok := cfg.Notify.Levels[level]
	if !ok || isOneShot(cfg.Origins["notify.via"]) {
		return nil
	}
	*cfg = cfg.routedBy(route)
	return nil
}

// routedBy returns cfg with notify.via replaced by a level's route.
func (cfg Config) routedBy(route NotifyLevel) Config {
	cfg.Notify.Via, cfg.Notify.Steps = route.Via, route.Steps
	return cfg
}

// NotifyStep selects one notification provider. Provider settings are references,
// never parsed or expanded by Tell.
type NotifyStep struct {
	Via     string `json:"-"`
	Config  string `json:"config,omitempty"`
	Tag     string `json:"tag,omitempty"`
	Format  string `json:"format,omitempty"`
	UrlsEnv string `json:"urls_env,omitempty"`
	Session string `json:"session,omitempty"`
	To      string `json:"to,omitempty"`
	Wait    string `json:"wait,omitempty"`
	Pushover
}

// DefaultAlertWait is how long an alert step waits for acknowledgement.
const DefaultAlertWait = 2 * time.Minute

// AlertWait returns the step wait rounded up to whole seconds, which macOS
// dialogs require, or the default.
func (s NotifyStep) AlertWait() time.Duration {
	if wait, err := time.ParseDuration(s.Wait); err == nil && wait > 0 {
		return (wait + time.Second - 1).Truncate(time.Second)
	}
	return DefaultAlertWait
}

func (n Notify) MarshalJSON() ([]byte, error) {
	var via any = n.Via
	fallbackOn, fallbackNotice := n.FallbackOn, n.FallbackNotice
	if len(n.Steps) > 0 {
		via = n.Steps
	}
	if n.cascades() {
		if len(fallbackOn) == 0 {
			fallbackOn = []string{"not_sent"}
		}
		if fallbackNotice == "" {
			fallbackNotice = "none"
		}
	}
	return json.Marshal(struct {
		Via            any                    `json:"via"`
		FallbackOn     []string               `json:"fallback_on,omitempty"`
		FallbackNotice string                 `json:"fallback_notice,omitempty"`
		Levels         map[string]NotifyLevel `json:"levels,omitempty"`
	}{via, fallbackOn, fallbackNotice, n.Levels})
}

// cascades reports whether notify.via or any level is an ordered route list,
// which is what fallback settings apply to.
func (n Notify) cascades() bool {
	if len(n.Steps) > 0 {
		return true
	}
	for _, level := range n.Levels {
		if len(level.Steps) > 0 {
			return true
		}
	}
	return false
}

// ContainsRoute reports whether notify.via or any step in its cascade uses route.
func (n Notify) ContainsRoute(route string) bool {
	if len(n.Steps) > 0 {
		for _, step := range n.Steps {
			if step.Via == route {
				return true
			}
		}
		return false
	}
	return n.Via == route
}

func (n *Notify) UnmarshalJSON(data []byte) error {
	var raw struct {
		Via            json.RawMessage        `json:"via"`
		FallbackOn     []string               `json:"fallback_on"`
		FallbackNotice string                 `json:"fallback_notice"`
		Levels         map[string]NotifyLevel `json:"levels"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var notify Notify
	notify.FallbackOn = raw.FallbackOn
	notify.FallbackNotice = raw.FallbackNotice
	notify.Levels = raw.Levels
	if len(raw.Via) == 0 {
		*n = notify
		return nil
	}
	if err := json.Unmarshal(raw.Via, &notify.Via); err == nil {
		*n = notify
		return nil
	}
	if err := json.Unmarshal(raw.Via, &notify.Steps); err != nil {
		return err
	}
	if len(notify.Steps) > 0 {
		notify.Via = notify.Steps[0].Via
	}
	*n = notify
	return nil
}

func (s *NotifyStep) UnmarshalJSON(data []byte) error {
	var route string
	if err := json.Unmarshal(data, &route); err == nil {
		s.Via = route
		return nil
	}
	var options map[string]json.RawMessage
	if err := json.Unmarshal(data, &options); err != nil || len(options) != 1 {
		return errors.New("invalid notify step")
	}
	for route, raw := range options {
		s.Via = route
		var values map[string]string
		if err := json.Unmarshal(raw, &values); err != nil {
			return err
		}
		s.Config, s.Tag, s.Format = values["config"], values["tag"], values["format"]
		s.UrlsEnv, s.Session, s.To, s.Wait = values["urls_env"], values["session"], values["to"], values["wait"]
		s.Pushover = Pushover{TokenEnv: values["token_env"], UserEnv: values["user_env"], Priority: values["priority"], Retry: values["retry"], Expire: values["expire"], Device: values["device"]}
	}
	return nil
}

func (s NotifyStep) MarshalJSON() ([]byte, error) {
	options := make(map[string]string)
	if s.Config != "" {
		options["config"] = s.Config
	}
	if s.Tag != "" {
		options["tag"] = s.Tag
	}
	if s.Format != "" {
		options["format"] = s.Format
	}
	if s.UrlsEnv != "" {
		options["urls_env"] = s.UrlsEnv
	}
	if s.Session != "" {
		options["session"] = s.Session
	}
	if s.To != "" {
		options["to"] = s.To
	}
	if s.Wait != "" {
		options["wait"] = s.Wait
	}
	for key, value := range map[string]string{"token_env": s.TokenEnv, "user_env": s.UserEnv, "priority": s.Priority, "retry": s.Retry, "expire": s.Expire, "device": s.Device} {
		if value != "" {
			options[key] = value
		}
	}
	if len(options) == 0 {
		return json.Marshal(s.Via)
	}
	return json.Marshal(map[string]any{s.Via: options})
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

type Listen struct {
	Slack  *Slack  `json:"slack,omitempty"`
	GitHub *GitHub `json:"github,omitempty"`
	HTTP   *HTTP   `json:"http,omitempty"`
	Routes []Route `json:"-"`
}
type Slack struct {
	AppTokenEnv string `json:"app_token_env"`
}
type GitHub struct {
	SecretEnv     string  `json:"secret_env"`
	RepositoryIDs []int64 `json:"repository_ids"`
}
type HTTP struct {
	Addr string `json:"addr"`
}

const defaultListenHTTPAddr = "127.0.0.1:8787"

type Route struct {
	Name   string               `json:"-"`
	Source string               `json:"-"`
	Type   string               `json:"-"`
	Match  map[string]Predicate `json:"-"`
	Run    []string             `json:"-"`
	Notify *NotifyAction        `json:"-"`
	Send   *SendAction          `json:"-"`
}

type NotifyAction struct {
	Message      string
	MessageParts []TemplatePart
	Title        string
	TitleParts   []TemplatePart
	TitleSet     bool
	Type         string
	Via          string
	HerdrSession string
	AppriseTag   string
}

type SendAction struct {
	Message      string
	MessageParts []TemplatePart
	Via          string
	To           string
	HerdrSession string
	Intent       string
}

type TemplatePart struct {
	Text string
	Path string
}

type Predicate struct {
	Value  any
	Prefix *string
}

var environmentName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
var routeName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
var githubEventName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,127}$`)
var matchPath = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*(?:\.[A-Za-z_][A-Za-z0-9_-]*)*$`)
var jsonNumber = regexp.MustCompile(`^-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?$`)

func validateRouteSyntax(routes []Route) error {
	names := make(map[string]bool, len(routes))
	for _, route := range routes {
		if !routeName.MatchString(route.Name) {
			return errors.New("listen.routes names must match [a-z0-9][a-z0-9_-]*")
		}
		if names[route.Name] {
			return errors.New("listen.routes names must be unique")
		}
		names[route.Name] = true
		if (route.Source != "slack" && route.Source != "github") || route.Type == "" || len(route.Type) > 128 || strings.ContainsFunc(route.Type, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return errors.New("listen.routes source must be slack or github and type must be a nonempty safe value")
		}
		if route.Source == "github" && !githubEventName.MatchString(route.Type) {
			return errors.New("listen.routes GitHub type must match [a-z][a-z0-9_]{0,127}")
		}
		actions := 0
		if len(route.Run) > 0 {
			actions++
			if strings.TrimSpace(route.Run[0]) == "" {
				return errors.New("listen.routes run executable must not be empty")
			}
			for _, arg := range route.Run {
				if strings.ContainsRune(arg, 0) {
					return errors.New("listen.routes run arguments must not contain NUL")
				}
			}
		}
		if route.Notify != nil {
			actions++
			if strings.TrimSpace(route.Notify.Message) == "" {
				return errors.New("listen.routes notify actions require a nonempty message")
			}
			messageParts, err := ParseTemplate(route.Notify.Message)
			if err != nil {
				return errors.New("listen.routes notify message has invalid template syntax")
			}
			route.Notify.MessageParts = messageParts
			titleParts, err := ParseTemplate(route.Notify.Title)
			if err != nil {
				return errors.New("listen.routes notify title has invalid template syntax")
			}
			route.Notify.TitleParts = titleParts
			if route.Notify.Type != "" && route.Notify.Type != "info" && route.Notify.Type != "success" && route.Notify.Type != "warning" && route.Notify.Type != "failure" {
				return errors.New("listen.routes notify type must be info, success, warning, or failure" + DidYouMean(route.Notify.Type, "info", "success", "warning", "failure"))
			}
			if route.Notify.Via != "" {
				if !validTemplateFreeSelector(route.Notify.Via) {
					return errors.New("listen.routes notify via is invalid")
				}
				switch route.Notify.Via {
				case "stderr", "desktop", "apprise", "shoutrrr", "pushover", "imessage", "herdr", "command":
				default:
					return errors.New("listen.routes notify via must be stderr, desktop, apprise, shoutrrr, pushover, imessage, herdr, or command" + DidYouMean(route.Notify.Via, "stderr", "desktop", "apprise", "shoutrrr", "pushover", "imessage", "herdr", "command"))
				}
			}
			if route.Notify.HerdrSession != "" && !validTemplateFreeSelector(route.Notify.HerdrSession) {
				return errors.New("listen.routes notify herdr_session is invalid")
			}
			if route.Notify.AppriseTag != "" && !validTemplateFreeSelector(route.Notify.AppriseTag) {
				return errors.New("listen.routes notify apprise_tag is invalid")
			}
		}
		if route.Send != nil {
			actions++
			if strings.TrimSpace(route.Send.Message) == "" {
				return errors.New("listen.routes send actions require a nonempty message")
			}
			messageParts, err := ParseTemplate(route.Send.Message)
			if err != nil {
				return errors.New("listen.routes send message has invalid template syntax")
			}
			route.Send.MessageParts = messageParts
			if route.Send.Via != "" && route.Send.Via != "hcom" && route.Send.Via != "herdr" {
				return errors.New("listen.routes send via must be hcom or herdr" + DidYouMean(route.Send.Via, "hcom", "herdr"))
			}
			if route.Send.To != "" && !validTemplateFreeSelector(route.Send.To) {
				return errors.New("listen.routes send to is invalid")
			}
			if route.Send.HerdrSession != "" && !validTemplateFreeSelector(route.Send.HerdrSession) {
				return errors.New("listen.routes send herdr_session is invalid")
			}
			if route.Send.Intent != "" && route.Send.Intent != "inform" {
				return errors.New("listen.routes send intent must be inform" + DidYouMean(route.Send.Intent, "inform"))
			}
		}
		if actions != 1 {
			return errors.New("listen.routes require exactly one run, notify, or send action")
		}
		for path, predicate := range route.Match {
			if !matchPath.MatchString(path) {
				return errors.New("listen.routes match paths must be dot-separated object paths")
			}
			if predicate.Prefix != nil {
				if predicate.Value != nil || strings.ContainsFunc(*predicate.Prefix, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
					return errors.New("listen.routes prefix predicates require a safe string")
				}
				continue
			}
			switch value := predicate.Value.(type) {
			case string, bool:
			case json.Number:
				if !jsonNumber.MatchString(string(value)) {
					return errors.New("listen.routes numeric predicates must be finite JSON numbers")
				}
			default:
				return errors.New("listen.routes predicates must be strings, finite numbers, booleans, or prefixes")
			}
		}
	}
	return nil
}

func validTemplateFreeSelector(value string) bool {
	return strings.TrimSpace(value) != "" && !strings.Contains(value, "${") && !strings.ContainsAny(value, "\x00\x1b\r\n")
}

func validateRoutes(cfg Config) error {
	if err := validateRouteSyntax(cfg.Listen.Routes); err != nil {
		return err
	}
	for _, route := range cfg.Listen.Routes {
		switch route.Source {
		case "slack":
			if cfg.Listen.Slack == nil {
				return errors.New("listen.routes reference slack, but listen.slack is not configured")
			}
		case "github":
			if cfg.Listen.GitHub == nil {
				return errors.New("listen.routes reference github, but listen.github is not configured")
			}
		default:
			return errors.New("listen.routes reference an unconfigured source")
		}
		if route.Notify != nil && route.Notify.Via == "shoutrrr" && cfg.Shoutrrr.UrlsEnv == "" {
			return errors.New("listen.routes notify via shoutrrr requires shoutrrr.urls_env")
		}
		if route.Notify != nil && route.Notify.Via == "imessage" && cfg.IMessage.To == "" {
			return errors.New("listen.routes notify via imessage requires imessage.to")
		}
		if route.Notify != nil && route.Notify.Via == "pushover" {
			if err := cfg.Pushover.validate(); err != nil {
				return fmt.Errorf("listen.routes notify via pushover: %w", err)
			}
		}
		if route.Notify != nil && route.Notify.Via == "" && cfg.Notify.ContainsRoute("alert") {
			return errors.New("listen.routes notify without via cannot inherit an alert step from notify.via; set listen.routes notify via explicitly")
		}
		if route.Send != nil {
			via := route.Send.Via
			if via == "" {
				via = cfg.Send.Via
			}
			to := route.Send.To
			if to == "" {
				to = cfg.Send.To
			}
			if to != "" && via != "" && !ValidRecipient(via, to) {
				return errors.New("listen.routes send recipient is invalid for its transport")
			}
			if to != "" && via == "" && !ValidRecipient("hcom", to) && !ValidRecipient("herdr", to) {
				return errors.New("listen.routes send recipient is invalid")
			}
		}
	}
	return nil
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
	Send     Send              `json:"send"`
	MCP      MCP               `json:"mcp"`
	Listen   Listen            `json:"listen"`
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
		if key == "secrets.policy" || key == "notify.command" || key == "notify.desktop.on_click" || key == "listen" || strings.HasPrefix(key, "listen.") {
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

func validateNotify(cfg Config, requireCommands bool) error {
	if !cfg.Notify.cascades() && (cfg.Notify.FallbackOnSet || cfg.Notify.NoticeSet) {
		return errors.New("notify.fallback_on and notify.fallback_notice require a list notify.via or notify.levels value")
	}
	if err := validateNotifyRoute(cfg, requireCommands); err != nil {
		return err
	}
	for _, level := range NotifyLevels {
		route, ok := cfg.Notify.Levels[level]
		if !ok {
			continue
		}
		if err := validateNotifyRoute(cfg.routedBy(route), requireCommands); err != nil {
			return fmt.Errorf("notify.levels.%s: %w", level, err)
		}
	}
	return nil
}

// validateNotifyRoute checks the selected notify.via route or cascade.
func validateNotifyRoute(cfg Config, requireCommands bool) error {
	if len(cfg.Notify.Steps) == 0 {
		if requireCommands && cfg.Notify.Via == "shoutrrr" && cfg.Shoutrrr.UrlsEnv == "" {
			return errors.New("shoutrrr.urls_env is required for the shoutrrr route")
		}
		if requireCommands && cfg.Notify.Via == "imessage" && cfg.IMessage.To == "" {
			return errors.New("imessage.to is required for the imessage route")
		}
		if requireCommands && cfg.Notify.Via == "pushover" {
			return cfg.Pushover.validate()
		}
		return nil
	}
	if len(cfg.Notify.FallbackOn) > 0 {
		seen := make(map[string]bool, len(cfg.Notify.FallbackOn))
		for _, outcome := range cfg.Notify.FallbackOn {
			if (outcome != "not_sent" && outcome != "failed") || seen[outcome] {
				return errors.New("notify.fallback_on may contain not_sent and failed only, without duplicates")
			}
			seen[outcome] = true
		}
	}
	if cfg.Notify.FallbackNotice != "" && cfg.Notify.FallbackNotice != "none" && cfg.Notify.FallbackNotice != "title" {
		return errors.New("notify.fallback_notice must be none or title")
	}
	steps, err := EffectiveNotifySteps(cfg)
	if err != nil {
		return err
	}
	for _, step := range steps {
		if requireCommands && step.Via == "command" && len(cfg.Notify.Command) == 0 {
			return errors.New("notify.command is required for a command step")
		}
		if requireCommands && step.Via == "shoutrrr" && step.UrlsEnv == "" {
			return errors.New("shoutrrr.urls_env or a step urls_env is required for a shoutrrr step")
		}
		if requireCommands && step.Via == "imessage" && step.To == "" {
			return errors.New("imessage.to or a step to is required for an imessage step")
		}
		if requireCommands && step.Via == "pushover" {
			if err := step.Pushover.validate(); err != nil {
				return err
			}
		}
	}
	return nil
}

// EffectiveNotifySteps resolves per-step settings against top-level settings and
// invocation overrides, without consulting provider environment values.
func EffectiveNotifySteps(cfg Config) ([]NotifyStep, error) {
	steps := cfg.Notify.Steps
	if len(steps) == 0 {
		steps = []NotifyStep{{Via: cfg.Notify.Via}}
	} else {
		steps = append([]NotifyStep(nil), steps...)
	}
	for i := range steps {
		step := &steps[i]
		if step.Via == "apprise" {
			if step.Config == "" || isOneShot(cfg.Origins["apprise.config"]) {
				step.Config = cfg.Apprise.Config
			}
			if step.Tag == "" || isOneShot(cfg.Origins["apprise.tag"]) {
				step.Tag = cfg.Apprise.Tag
			}
			if step.Format == "" || isOneShot(cfg.Origins["apprise.format"]) {
				step.Format = cfg.Apprise.Format
			}
			if step.UrlsEnv != "" && (step.Config != "" || step.Tag != "") {
				return nil, errors.New("apprise urls_env cannot be combined with effective apprise.config or apprise.tag")
			}
		}
		if step.Via == "shoutrrr" && (step.UrlsEnv == "" || isOneShot(cfg.Origins["shoutrrr.urls_env"])) {
			step.UrlsEnv = cfg.Shoutrrr.UrlsEnv
		}
		if step.Via == "herdr" && (step.Session == "" || isOneShot(cfg.Origins["herdr.session"])) {
			step.Session = cfg.Herdr.Session
		}
		if step.Via == "imessage" && (step.To == "" || isOneShot(cfg.Origins["imessage.to"])) {
			step.To = cfg.IMessage.To
		}
		if step.Via == "pushover" {
			if isOneShot(cfg.Origins["pushover.priority"]) {
				step.Pushover.Priority = cfg.Pushover.Priority
			}
			step.Pushover = step.Pushover.merge(cfg.Pushover)
		}
	}
	return steps, nil
}

func isOneShot(origin string) bool {
	return strings.HasPrefix(origin, "flag:") || strings.HasPrefix(origin, "env:") || strings.HasPrefix(origin, "mcp:")
}

func NotifyStepLabel(step NotifyStep) string {
	switch step.Via {
	case "apprise":
		switch {
		case step.Tag != "":
			return "apprise:" + step.Tag
		case step.Config != "":
			return "apprise:" + filepath.Base(step.Config)
		case step.UrlsEnv != "":
			return "apprise:" + step.UrlsEnv
		}
	case "shoutrrr":
		if step.UrlsEnv != "" {
			return "shoutrrr:" + step.UrlsEnv
		}
	}
	return step.Via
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
		"send.via": cfg.Send.Via, "send.to": cfg.Send.To, "send.from": cfg.Send.From, "secrets.policy": cfg.Secrets.Policy,
		"mcp.agent_targets":            fmt.Sprint(cfg.MCP.AgentTargets),
		"listen.slack.app_token_env":   cfg.SlackTokenEnv(),
		"listen.github.secret_env":     cfg.GitHubSecretEnv(),
		"listen.github.repository_ids": repositoryIDs(cfg.Listen.GitHub),
		"listen.http.addr":             cfg.HTTPAddr(),
		"listen.routes":                strconv.Itoa(len(cfg.Listen.Routes)),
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
		case "stderr", "desktop", "alert", "apprise", "shoutrrr", "imessage", "pushover", "herdr", "command":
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
			return errors.New("notify.via must be stderr, desktop, alert, apprise, shoutrrr, imessage, pushover, herdr, command, or an ordered route list" + DidYouMean(value, notifyRoutes...))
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
	switch value.key {
	case "secrets.policy", "notify.command", "notify.desktop.on_click":
		return fmt.Errorf("config %s:%d: %s is personal policy; set it in user config, .git/tell.yaml, or --config instead of shared tell.yaml", path, value.line, value.key)
	case "notify.via", "notify.fallback_on", "notify.fallback_notice", "apprise.config", "herdr.session", "shoutrrr.urls_env", "imessage.to", "send.via", "send.to", "send.from", "mcp.agent_targets":
		return fmt.Errorf("config %s:%d: %s is personal routing; set it in user config, .git/tell.yaml, --config, environment, or flags instead of shared tell.yaml", path, value.line, value.key)
	default:
		return fmt.Errorf("config %s:%d: %s is personal routing; set it in user config, .git/tell.yaml, or --config instead of shared tell.yaml", path, value.line, value.key)
	}
}

// ProjectDir follows Noon's nearest config/Git boundary convention, including
// worktree .git files. An explicit project selects exactly that directory.
func ProjectDir(input Input) (string, error) {
	start := input.CWD
	if input.Project != nil {
		if strings.TrimSpace(*input.Project) == "" {
			return "", errors.New("project must not be empty")
		}
		start = resolvePath(input.CWD, *input.Project)
	}
	start, err := filepath.Abs(start)
	if err != nil {
		return "", err
	}
	start, err = filepath.EvalSymlinks(start)
	if err != nil {
		return "", fmt.Errorf("project: %w", err)
	}
	info, err := os.Stat(start)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("project %s is not a directory", start)
	}
	if input.Project != nil {
		return start, nil
	}
	for dir := start; ; dir = filepath.Dir(dir) {
		for _, name := range []string{"tell.yaml", ".git"} {
			if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
				return dir, nil
			} else if !errors.Is(err, os.ErrNotExist) {
				return "", fmt.Errorf("discover project: %w", err)
			}
		}
		if filepath.Dir(dir) == dir {
			return start, nil
		}
	}
}

// gitCommonDir returns the project's common Git directory, shared by linked
// worktrees, or "" when the project has no valid .git. Git refuses to commit
// paths inside it, so repository content cannot place personal config there.
// Only .git, HEAD, and commondir are read; git never runs.
//
// Symlinks at .git or its resolved targets are ignored. When .git is a pointer
// file (gitdir: ...), targets inside the project tree or lacking real Git
// directory layout (HEAD, plus objects/ and refs/ on the common directory) are
// ignored so untrusted extracted archives cannot smuggle personal config.
func gitCommonDir(project string) (string, error) {
	marker := filepath.Join(project, ".git")
	info, err := os.Lstat(marker)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("git directory %s: %w", marker, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", nil
	}
	gitDir := marker
	fromPointer := !info.IsDir()
	if fromPointer {
		line, err := readGitPointer(marker)
		target, ok := strings.CutPrefix(line, "gitdir: ")
		if err == nil && (!ok || target == "") {
			err = errors.New("want a gitdir: line")
		}
		if err != nil {
			return "", fmt.Errorf("git directory %s: %w", marker, err)
		}
		gitDir = resolvePath(project, target)
		if !isExternalGitDir(project, gitDir) {
			return "", nil
		}
	} else if !isGitDir(gitDir) {
		return "", nil
	}
	// Linked worktrees name the shared directory in commondir; others are it.
	common, err := readGitPointer(filepath.Join(gitDir, "commondir"))
	if errors.Is(err, os.ErrNotExist) {
		if !isGitCommonDir(gitDir) {
			return "", nil
		}
		return gitDir, nil
	}
	if err == nil && common == "" {
		err = errors.New("empty")
	}
	if err != nil {
		return "", fmt.Errorf("git directory %s: commondir: %w", gitDir, err)
	}
	commonDir := resolvePath(gitDir, common)
	if fromPointer && !isExternalGitDir(project, commonDir) {
		return "", nil
	}
	if !isGitDir(commonDir) || !isGitCommonDir(commonDir) {
		return "", nil
	}
	return commonDir, nil
}

func isExternalGitDir(project, dir string) bool {
	if isWithinDir(project, dir) || !isGitDir(dir) {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(dir); err != nil || isWithinDir(project, resolved) {
		return false
	}
	return true
}

func isWithinDir(base, target string) bool {
	rel, err := filepath.Rel(filepath.Clean(base), filepath.Clean(target))
	if err != nil {
		return true
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func isGitDir(dir string) bool {
	info, err := os.Lstat(dir)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false
	}
	return isValidGitHEAD(filepath.Join(dir, "HEAD"))
}

func isGitCommonDir(dir string) bool {
	for _, name := range []string{"objects", "refs"} {
		info, err := os.Lstat(filepath.Join(dir, name))
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return false
		}
	}
	return true
}

func isValidGitHEAD(path string) bool {
	line, err := readGitPointer(path)
	if err != nil || line == "" {
		return false
	}
	if ref, ok := strings.CutPrefix(line, "ref: "); ok {
		return ref != "" && !strings.ContainsAny(ref, " \t\r\n")
	}
	if len(line) != 40 && len(line) != 64 {
		return false
	}
	for i := 0; i < len(line); i++ {
		c := line[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func readGitPointer(path string) (string, error) {
	// Opening a FIFO or device could block or read without bound; refuse symlinks.
	if info, err := os.Lstat(path); err != nil {
		return "", err
	} else if !info.Mode().IsRegular() {
		return "", errors.New("must be a regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	const maxSize = 4096
	data, err := io.ReadAll(io.LimitReader(file, maxSize+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxSize {
		return "", errors.New("exceeds 4 KiB")
	}
	return strings.TrimRight(string(data), "\r\n"), nil
}

func resolvePath(base, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(base, path)
}
