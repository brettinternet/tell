package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

type Listen struct {
	Slack    *Slack          `json:"slack,omitempty"`
	GitHub   *GitHub         `json:"github,omitempty"`
	Pushover *ListenPushover `json:"pushover,omitempty"`
	HTTP     *HTTP           `json:"http,omitempty"`
	Routes   []Route         `json:"-"`
}

type Slack struct {
	AppTokenEnv string `json:"app_token_env"`
}

type GitHub struct {
	SecretEnv     string  `json:"secret_env"`
	RepositoryIDs []int64 `json:"repository_ids"`
}

type ListenPushover struct {
	CallbackSecretEnv string `json:"callback_secret_env"`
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
		if (route.Source != "slack" && route.Source != "github" && route.Source != "pushover") || route.Type == "" || len(route.Type) > 128 || strings.ContainsFunc(route.Type, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return errors.New("listen.routes source must be slack, github, or pushover and type must be a nonempty safe value")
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
				case "stderr", "desktop", "apprise", "shoutrrr", "pushover", "inbox", "imessage", "herdr", "command":
				default:
					return errors.New("listen.routes notify via must be stderr, desktop, apprise, shoutrrr, pushover, inbox, imessage, herdr, or command" + DidYouMean(route.Notify.Via, "stderr", "desktop", "apprise", "shoutrrr", "pushover", "inbox", "imessage", "herdr", "command"))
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
		case "pushover":
			if cfg.Listen.Pushover == nil {
				return errors.New("listen.routes reference pushover, but listen.pushover is not configured")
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
		if route.Notify != nil && route.Notify.Via == "inbox" {
			if err := cfg.Inbox.validate(); err != nil {
				return fmt.Errorf("listen.routes notify via inbox: %w", err)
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
