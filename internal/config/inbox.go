package config

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

// Inbox configures the personal-only Agent Inbox HTTP notify route
// (POST /v1/events). Bearer tokens are referenced by environment variable name
// only and never appear in configuration or diagnostics.
type Inbox struct {
	URL      string `json:"url,omitempty"`
	URLEnv   string `json:"url_env,omitempty"`
	TokenEnv string `json:"token_env,omitempty"`
	Machine  string `json:"machine,omitempty"`
	Urgency  string `json:"urgency,omitempty"`
}

var inboxMachinePattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// NormalizeInboxEventsURL validates an Agent Inbox base URL or full /v1/events
// URL and returns the normalized POST /v1/events endpoint. Only http and https
// URLs without userinfo, query parameters, fragments, whitespace, or control
// characters are accepted.
func NormalizeInboxEventsURL(raw string) (string, error) {
	if raw == "" || len(raw) > 512 || strings.ContainsFunc(raw, func(r rune) bool { return r == ' ' || !unicode.IsPrint(r) }) {
		return "", errors.New("inbox url must be an absolute http or https URL without credentials, query, fragment, whitespace, or control characters, at most 512 bytes")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Hostname() == "" || u.User != nil || strings.ContainsAny(raw, "?#") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" {
		return "", errors.New("inbox url must be an absolute http or https URL without credentials, query, or fragment")
	}
	cleanPath := strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(cleanPath, "/v1/events") {
		cleanPath += "/v1/events"
	}
	u.Path = cleanPath
	u.RawPath = ""
	return u.String(), nil
}

// applyInboxOption validates one inbox key shared by the top-level block and
// cascade step options.
func applyInboxOption(in *Inbox, key, value string) error {
	switch key {
	case "url":
		if _, err := NormalizeInboxEventsURL(value); err != nil {
			return err
		}
		in.URL = value
	case "url_env":
		if !environmentName.MatchString(value) {
			return errors.New("inbox url_env must be an environment variable name")
		}
		in.URLEnv = value
	case "token_env":
		if !environmentName.MatchString(value) {
			return errors.New("inbox token_env must be an environment variable name")
		}
		in.TokenEnv = value
	case "machine":
		if !inboxMachinePattern.MatchString(value) {
			return errors.New("inbox machine must match [A-Za-z0-9._-]{1,64}")
		}
		in.Machine = value
	case "urgency":
		switch value {
		case "low", "normal", "high":
			in.Urgency = value
		default:
			return errors.New("inbox urgency must be low, normal, or high" + DidYouMean(value, "low", "normal", "high"))
		}
	default:
		return errors.New("unknown inbox option " + key + DidYouMean(key, "url", "url_env", "token_env", "machine", "urgency"))
	}
	return nil
}

func (in Inbox) merge(base Inbox) Inbox {
	if in.URL == "" && in.URLEnv == "" {
		in.URL = base.URL
		in.URLEnv = base.URLEnv
	}
	if in.TokenEnv == "" {
		in.TokenEnv = base.TokenEnv
	}
	if in.Machine == "" {
		in.Machine = base.Machine
	}
	if in.Urgency == "" {
		in.Urgency = base.Urgency
	}
	return in
}

func (in Inbox) validate() error {
	if in.URL != "" && in.URLEnv != "" {
		return errors.New("inbox.url and inbox.url_env cannot be used together")
	}
	if in.URL == "" && in.URLEnv == "" {
		return errors.New("inbox.url or inbox.url_env (or step options) is required for an inbox step")
	}
	if in.URL != "" {
		if _, err := NormalizeInboxEventsURL(in.URL); err != nil {
			return err
		}
	}
	if in.TokenEnv == "" {
		return errors.New("inbox.token_env (or step token_env) is required for an inbox step")
	}
	return nil
}
