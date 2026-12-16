package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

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
	// LevelSelected records that the caller explicitly selected a level.
	LevelSelected bool `json:"-"`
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
	cfg.Notify.LevelSelected = true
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
	Inbox Inbox `json:"-"`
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
		if route == "inbox" {
			s.Inbox = Inbox{URL: values["url"], URLEnv: values["url_env"], TokenEnv: values["token_env"], Machine: values["machine"], Urgency: values["urgency"]}
		} else {
			s.Pushover = Pushover{TokenEnv: values["token_env"], UserEnv: values["user_env"], Priority: values["priority"], Retry: values["retry"], Expire: values["expire"], Device: values["device"]}
		}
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
	if s.Via == "inbox" {
		for key, value := range map[string]string{"url": s.Inbox.URL, "url_env": s.Inbox.URLEnv, "token_env": s.Inbox.TokenEnv, "machine": s.Inbox.Machine, "urgency": s.Inbox.Urgency} {
			if value != "" {
				options[key] = value
			}
		}
	} else {
		for key, value := range map[string]string{"token_env": s.TokenEnv, "user_env": s.UserEnv, "priority": s.Priority, "retry": s.Retry, "expire": s.Expire, "device": s.Device} {
			if value != "" {
				options[key] = value
			}
		}
	}
	if len(options) == 0 {
		return json.Marshal(s.Via)
	}
	return json.Marshal(map[string]any{s.Via: options})
}

func validateNotify(cfg Config, requireCommands bool) error {
	if cfg.Inbox.URL != "" && cfg.Inbox.URLEnv != "" {
		return errors.New("inbox.url and inbox.url_env cannot be used together")
	}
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
		if requireCommands && cfg.Notify.Via == "inbox" {
			return cfg.Inbox.validate()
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
		if requireCommands && step.Via == "inbox" {
			if err := step.Inbox.validate(); err != nil {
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
		if step.Via == "inbox" {
			step.Inbox = step.Inbox.merge(cfg.Inbox)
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
	case "inbox":
		switch {
		case step.Inbox.Machine != "":
			return "inbox:" + step.Inbox.Machine
		case step.Inbox.URLEnv != "":
			return "inbox:" + step.Inbox.URLEnv
		}
	}
	return step.Via
}
