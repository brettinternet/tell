package config

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Open configures personal-only macOS/desktop URL routing (`tell open` and
// Tell.app URL events): Herdr focus links, Slack desktop deep-link rewrites,
// and ordered browser/profile rules.
type Open struct {
	DefaultBrowser     string            `json:"default_browser,omitempty"`
	DefaultUserDataDir string            `json:"default_user_data_dir,omitempty"`
	DefaultProfile     string            `json:"default_profile,omitempty"`
	SlackTeams         map[string]string `json:"slack_teams,omitempty"`
	Herdr              OpenHerdr         `json:"herdr"`
	Rules              []OpenRule        `json:"rules,omitempty"`
}

// OpenHerdr configures Herdr focus link handling (tell://herdr?... and
// optional https://<focus_host>/focus/herdr?... URLs).
type OpenHerdr struct {
	App       string   `json:"app,omitempty"`
	FocusHost string   `json:"focus_host,omitempty"`
	Session   string   `json:"session,omitempty"`
	Machines  []string `json:"machines,omitempty"`
}

// OpenRule matches an http(s) URL and selects a target browser and/or profile.
type OpenRule struct {
	Match       OpenMatch `json:"match"`
	Browser     string    `json:"browser,omitempty"`
	UserDataDir string    `json:"user_data_dir,omitempty"`
	Profile     string    `json:"profile,omitempty"`
}

// OpenMatch holds host patterns and optional path prefixes for one OpenRule.
type OpenMatch struct {
	Hosts        []string `json:"hosts"`
	PathPrefixes []string `json:"path_prefixes,omitempty"`
}

var (
	slackWorkspacePattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	slackTeamIDPattern    = regexp.MustCompile(`^[TE][A-Z0-9]{4,32}$`)
	bundleIDPattern       = regexp.MustCompile(`^[A-Za-z0-9.-]{1,128}$`)
	hostLabelPattern      = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
)

func validateOpenBrowser(value, field string) error {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return fmt.Errorf("%s must not be empty", field)
	}
	if strings.ContainsAny(value, "\x00\x1b\r\n") {
		return fmt.Errorf("%s contains control characters", field)
	}
	if strings.HasPrefix(trimmed, "-") {
		return fmt.Errorf("%s must not start with '-'", field)
	}
	lower := strings.ToLower(trimmed)
	if lower == "tell" || lower == "tell.app" || lower == "com.brettinternet.tell" || strings.HasSuffix(lower, "/tell.app") {
		return fmt.Errorf("%s must not target Tell itself (would loop URL handling)", field)
	}
	return nil
}

func validateOpenFlagValue(value, field string) error {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return fmt.Errorf("%s must not be empty", field)
	}
	if strings.ContainsAny(value, "\x00\x1b\r\n") {
		return fmt.Errorf("%s contains control characters", field)
	}
	if strings.HasPrefix(trimmed, "-") {
		return fmt.Errorf("%s must not start with '-'", field)
	}
	return nil
}

func validateHostname(host string, allowWildcard bool) error {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" || len(h) > 253 {
		return errors.New("host must be a non-empty DNS hostname")
	}
	if strings.Contains(h, "://") || strings.ContainsAny(h, "/:?#@ \t\r\n") {
		return errors.New("host must be a bare hostname without scheme, port, or path")
	}
	if rest, wildcard := strings.CutPrefix(h, "*."); wildcard {
		if !allowWildcard {
			return errors.New("wildcard hosts are not allowed here")
		}
		h = rest
		if !strings.Contains(h, ".") {
			return errors.New("wildcard host must specify at least a domain and TLD (e.g. *.example.com)")
		}
	}
	if strings.HasPrefix(h, ".") || strings.HasSuffix(h, ".") {
		return errors.New("host must not start or end with '.'")
	}
	labels := strings.Split(h, ".")
	for _, label := range labels {
		if !hostLabelPattern.MatchString(label) {
			return errors.New("host contains an invalid DNS label")
		}
	}
	return nil
}

func parseOpenSlackTeams(node *yaml.Node) (map[string]string, error) {
	if node.Kind != yaml.MappingNode || node.Tag != "!!map" || node.Anchor != "" {
		return nil, fmt.Errorf("line %d: open.slack_teams must be a mapping without anchors or aliases", node.Line)
	}
	teams := make(map[string]string, len(node.Content)/2)
	for i := 0; i < len(node.Content); i += 2 {
		key, val := node.Content[i], node.Content[i+1]
		if key.Kind != yaml.ScalarNode || key.Tag != "!!str" || key.Anchor != "" {
			return nil, fmt.Errorf("line %d: open.slack_teams keys must be workspace subdomain strings", key.Line)
		}
		if val.Kind != yaml.ScalarNode || val.Tag != "!!str" || val.Anchor != "" {
			return nil, fmt.Errorf("line %d: open.slack_teams values must be Slack team ID strings", val.Line)
		}
		ws := strings.ToLower(strings.TrimSpace(key.Value))
		if !slackWorkspacePattern.MatchString(ws) {
			return nil, fmt.Errorf("line %d: open.slack_teams key %q must be a Slack workspace subdomain", key.Line, key.Value)
		}
		if _, dup := teams[ws]; dup {
			return nil, fmt.Errorf("line %d: duplicate open.slack_teams workspace %q", key.Line, ws)
		}
		teamID := strings.TrimSpace(val.Value)
		if !slackTeamIDPattern.MatchString(teamID) {
			return nil, fmt.Errorf("line %d: open.slack_teams.%s must be a Slack team or enterprise ID matching [TE][A-Z0-9]{4,32}", val.Line, ws)
		}
		teams[ws] = teamID
	}
	return teams, nil
}

func parseOpenMachines(node *yaml.Node) ([]string, error) {
	items, err := parseStringList(node, "open.herdr.machines")
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, m := range items {
		if !inboxMachinePattern.MatchString(m) {
			return nil, fmt.Errorf("line %d: open.herdr.machines entry must match [A-Za-z0-9._-]{1,64}", node.Line)
		}
		if !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	return out, nil
}

func parseOpenRules(node *yaml.Node) ([]OpenRule, error) {
	if node.Kind != yaml.SequenceNode || node.Tag != "!!seq" || node.Anchor != "" {
		return nil, fmt.Errorf("line %d: open.rules must be a list without anchors or aliases", node.Line)
	}
	rules := make([]OpenRule, 0, len(node.Content))
	for _, item := range node.Content {
		if item.Kind != yaml.MappingNode || item.Tag != "!!map" || item.Anchor != "" {
			return nil, fmt.Errorf("line %d: open.rules entries must be mappings without anchors or aliases", item.Line)
		}
		rule, err := parseOpenRule(item)
		if err != nil {
			return nil, err
		}
		rules = append(rules, rule)
	}
	return rules, nil
}

func parseOpenRule(node *yaml.Node) (OpenRule, error) {
	var rule OpenRule
	seen := map[string]bool{}
	for i := 0; i < len(node.Content); i += 2 {
		key, val := node.Content[i], node.Content[i+1]
		if key.Kind != yaml.ScalarNode || key.Tag != "!!str" || key.Anchor != "" {
			return OpenRule{}, fmt.Errorf("line %d: open.rules keys must be strings", key.Line)
		}
		if seen[key.Value] {
			return OpenRule{}, fmt.Errorf("line %d: duplicate open.rules field %q", key.Line, key.Value)
		}
		seen[key.Value] = true
		if val.Anchor != "" || val.Kind == yaml.AliasNode {
			return OpenRule{}, fmt.Errorf("line %d: anchors and aliases are not supported", val.Line)
		}
		switch key.Value {
		case "match":
			m, err := parseOpenMatch(val)
			if err != nil {
				return OpenRule{}, err
			}
			rule.Match = m
		case "browser":
			if val.Kind != yaml.ScalarNode || val.Tag != "!!str" {
				return OpenRule{}, fmt.Errorf("line %d: open.rules[].browser must be a string", val.Line)
			}
			if err := validateOpenBrowser(val.Value, "open.rules[].browser"); err != nil {
				return OpenRule{}, fmt.Errorf("line %d: %w", val.Line, err)
			}
			rule.Browser = val.Value
		case "user_data_dir":
			if val.Kind != yaml.ScalarNode || val.Tag != "!!str" {
				return OpenRule{}, fmt.Errorf("line %d: open.rules[].user_data_dir must be a string", val.Line)
			}
			if err := validateOpenFlagValue(val.Value, "open.rules[].user_data_dir"); err != nil {
				return OpenRule{}, fmt.Errorf("line %d: %w", val.Line, err)
			}
			rule.UserDataDir = val.Value
		case "profile":
			if val.Kind != yaml.ScalarNode || val.Tag != "!!str" {
				return OpenRule{}, fmt.Errorf("line %d: open.rules[].profile must be a string", val.Line)
			}
			if err := validateOpenFlagValue(val.Value, "open.rules[].profile"); err != nil {
				return OpenRule{}, fmt.Errorf("line %d: %w", val.Line, err)
			}
			rule.Profile = val.Value
		default:
			return OpenRule{}, fmt.Errorf("line %d: unknown open.rules field %q%s", key.Line, key.Value, DidYouMean(key.Value, "match", "browser", "user_data_dir", "profile"))
		}
	}
	if len(rule.Match.Hosts) == 0 {
		return OpenRule{}, fmt.Errorf("line %d: open.rules entry requires match.hosts", node.Line)
	}
	if rule.Browser == "" && rule.UserDataDir == "" && rule.Profile == "" {
		return OpenRule{}, fmt.Errorf("line %d: open.rules entry must set browser, user_data_dir, or profile", node.Line)
	}
	return rule, nil
}

func parseOpenMatch(node *yaml.Node) (OpenMatch, error) {
	if node.Kind != yaml.MappingNode || node.Tag != "!!map" || node.Anchor != "" {
		return OpenMatch{}, fmt.Errorf("line %d: open.rules[].match must be a mapping without anchors or aliases", node.Line)
	}
	var m OpenMatch
	seen := map[string]bool{}
	for i := 0; i < len(node.Content); i += 2 {
		key, val := node.Content[i], node.Content[i+1]
		if key.Kind != yaml.ScalarNode || key.Tag != "!!str" || key.Anchor != "" {
			return OpenMatch{}, fmt.Errorf("line %d: open.rules[].match keys must be strings", key.Line)
		}
		if seen[key.Value] {
			return OpenMatch{}, fmt.Errorf("line %d: duplicate open.rules[].match field %q", key.Line, key.Value)
		}
		seen[key.Value] = true
		switch key.Value {
		case "hosts":
			hosts, err := parseStringList(val, "open.rules[].match.hosts")
			if err != nil {
				return OpenMatch{}, err
			}
			norm := make([]string, 0, len(hosts))
			for _, h := range hosts {
				if err := validateHostname(h, true); err != nil {
					return OpenMatch{}, fmt.Errorf("line %d: open.rules[].match.hosts: %w", val.Line, err)
				}
				norm = append(norm, strings.ToLower(strings.TrimSpace(h)))
			}
			m.Hosts = norm
		case "path_prefixes":
			prefixes, err := parseStringList(val, "open.rules[].match.path_prefixes")
			if err != nil {
				return OpenMatch{}, err
			}
			for _, p := range prefixes {
				if !strings.HasPrefix(p, "/") {
					return OpenMatch{}, fmt.Errorf("line %d: open.rules[].match.path_prefixes entries must start with '/'", val.Line)
				}
				if _, err := url.ParseRequestURI(p); err != nil {
					return OpenMatch{}, fmt.Errorf("line %d: open.rules[].match.path_prefixes entry is not a valid URL path", val.Line)
				}
			}
			m.PathPrefixes = prefixes
		default:
			return OpenMatch{}, fmt.Errorf("line %d: unknown open.rules[].match field %q%s", key.Line, key.Value, DidYouMean(key.Value, "hosts", "path_prefixes"))
		}
	}
	if len(m.Hosts) == 0 {
		return OpenMatch{}, fmt.Errorf("line %d: open.rules[].match.hosts must not be empty", node.Line)
	}
	return m, nil
}
