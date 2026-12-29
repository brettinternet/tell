// Package open routes desktop URLs according to personal Tell configuration:
// herdr-core terminal focus links, Slack desktop deep-link rewrites, and
// ordered browser/profile rules.
package open

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/brettinternet/tell/internal/config"
)

const (
	defaultHerdrApp = "dev.herdr.app"
	maxURLLength    = 4096
)

var (
	terminalPattern  = regexp.MustCompile(`^t[A-Za-z0-9]{1,16}$`)
	machinePattern   = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	slackChanPattern = regexp.MustCompile(`^[CGD][A-Z0-9]{4,32}$`)
	slackTeamPattern = regexp.MustCompile(`^[TE][A-Z0-9]{4,32}$`)
	slackPNumPattern = regexp.MustCompile(`^p(\d{10})(\d{6})$`)
	slackTSPattern   = regexp.MustCompile(`^\d{10}\.\d{6}$`)
)

// Command is one literal argv invocation (never shell-interpolated).
type Command struct {
	Argv []string `json:"argv"`
}

// Plan describes how a URL will be routed without side effects.
type Plan struct {
	Kind     string    `json:"kind"`
	URL      string    `json:"url"`
	Target   string    `json:"target"`
	Commands []Command `json:"commands"`
}

// FindHerdrApp locates the herdr-app (herdr-core) executable even under
// launchd's minimal PATH.
func FindHerdrApp() string {
	if envBin := strings.TrimSpace(os.Getenv("HERDR_APP_BIN_PATH")); filepath.IsAbs(envBin) && isExecutable(envBin) {
		return envBin
	}
	if path, err := exec.LookPath("herdr-app"); err == nil && isExecutable(path) {
		return path
	}
	candidates := []string{
		"/opt/homebrew/bin/herdr-app",
		"/usr/local/bin/herdr-app",
	}
	if home, _ := os.UserHomeDir(); home != "" {
		candidates = append(candidates, filepath.Join(home, ".local", "bin", "herdr-app"))
	}
	for _, candidate := range candidates {
		if isExecutable(candidate) {
			return candidate
		}
	}
	return "herdr-app"
}

func isExecutable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0
}

// Resolve computes the deterministic routing Plan for rawURL without executing
// any commands.
func Resolve(cfg config.Open, rawURL, platform string) (Plan, error) {
	if err := validateRawURL(rawURL); err != nil {
		return Plan{}, err
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return Plan{}, errors.New("invalid URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if isHerdrFocusURL(cfg.Herdr, u, scheme) {
		return resolveHerdr(cfg.Herdr, u, rawURL, platform)
	}
	if scheme == "file" {
		return resolveBrowser(cfg, u, rawURL, platform)
	}
	if scheme != "http" && scheme != "https" {
		return Plan{}, fmt.Errorf("unsupported URL scheme %q (expected http, https, file, or tell://herdr)", scheme)
	}
	if u.Host == "" || u.Hostname() == "" {
		return Plan{}, errors.New("URL must include a hostname")
	}
	if slackURI, ok := rewriteSlackURL(cfg.SlackTeams, u, scheme); ok {
		return resolveSlack(rawURL, slackURI, platform)
	}
	return resolveBrowser(cfg, u, rawURL, platform)
}

func validateRawURL(rawURL string) error {
	if strings.TrimSpace(rawURL) == "" {
		return errors.New("URL must not be empty")
	}
	if len(rawURL) > maxURLLength {
		return fmt.Errorf("URL exceeds maximum length (%d bytes)", maxURLLength)
	}
	if strings.ContainsFunc(rawURL, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return errors.New("URL contains control characters")
	}
	return nil
}

func isHerdrFocusURL(cfg config.OpenHerdr, u *url.URL, scheme string) bool {
	if scheme == "tell" && strings.EqualFold(u.Host, "herdr") {
		return true
	}
	if (scheme == "https" || scheme == "http") && cfg.FocusHost != "" && strings.EqualFold(u.Hostname(), cfg.FocusHost) {
		p := strings.TrimRight(u.Path, "/")
		return p == "/focus/herdr"
	}
	return false
}

// resolveHerdr plans a herdr-core terminal focus.
func resolveHerdr(cfg config.OpenHerdr, u *url.URL, rawURL, platform string) (Plan, error) {
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return Plan{}, errors.New("herdr focus query is invalid")
	}
	if q.Has("workspace") || q.Has("tab") || q.Has("pane") {
		return Plan{}, errors.New("herdr focus workspace, tab, and pane are not supported; use terminal")
	}
	machine := strings.TrimSpace(q.Get("machine"))
	if machine != "" && machine != "local" {
		if !machinePattern.MatchString(machine) {
			return Plan{}, errors.New("herdr focus machine identifier is invalid")
		}
		if !slices.Contains(cfg.Machines, machine) {
			return Plan{}, fmt.Errorf("herdr focus machine %q is not allowlisted in open.herdr.machines", machine)
		}
	}
	terminal := strings.TrimSpace(q.Get("terminal"))
	if !terminalPattern.MatchString(terminal) {
		return Plan{}, errors.New("herdr focus terminal ID is invalid")
	}
	target := terminal
	if machine != "" && machine != "local" {
		target = machine + "/" + terminal
	}
	commands := []Command{{Argv: []string{FindHerdrApp(), "do", "agent.focus", "--terminal", target}}}
	if platform == "darwin" {
		commands = append(commands, Command{Argv: []string{"/usr/bin/open", "-b", firstNonEmpty(cfg.App, defaultHerdrApp)}})
	}
	return Plan{
		Kind:     "herdr",
		URL:      rawURL,
		Target:   target,
		Commands: commands,
	}, nil
}

func rewriteSlackURL(teams map[string]string, u *url.URL, scheme string) (string, bool) {
	if scheme != "https" {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	if host == "app.slack.com" {
		return rewriteAppSlackURL(u)
	}
	workspace, ok := strings.CutSuffix(host, ".enterprise.slack.com")
	if !ok {
		workspace, ok = strings.CutSuffix(host, ".slack.com")
	}
	if !ok || workspace == "" || strings.Contains(workspace, ".") {
		return "", false
	}
	teamID, configured := teams[workspace]
	if !configured || !slackTeamPattern.MatchString(teamID) {
		return "", false
	}
	segments := splitPath(u.Path)
	if len(segments) < 2 || segments[0] != "archives" {
		return "", false
	}
	channelID := segments[1]
	if !slackChanPattern.MatchString(channelID) {
		return "", false
	}
	var messageTS string
	if len(segments) >= 3 {
		if m := slackPNumPattern.FindStringSubmatch(segments[2]); len(m) == 3 {
			messageTS = m[1] + "." + m[2]
		}
	}
	threadTS := strings.TrimSpace(u.Query().Get("thread_ts"))
	if !slackTSPattern.MatchString(threadTS) {
		threadTS = ""
	}
	return formatSlackChannelURI(teamID, channelID, messageTS, threadTS), true
}

func rewriteAppSlackURL(u *url.URL) (string, bool) {
	segments := splitPath(u.Path)
	// /client/<T...>/<C...>[/thread/<C...>-<ts>]
	if len(segments) < 3 || segments[0] != "client" {
		return "", false
	}
	teamID, channelID := segments[1], segments[2]
	if !slackTeamPattern.MatchString(teamID) || !slackChanPattern.MatchString(channelID) {
		return "", false
	}
	var messageTS string
	if len(segments) >= 5 && segments[3] == "thread" {
		threadChannel, after, ok := strings.Cut(segments[4], "-")
		if !ok || threadChannel != channelID {
			return "", false
		}
		if slackTSPattern.MatchString(after) {
			messageTS = after
		}
	}
	return formatSlackChannelURI(teamID, channelID, messageTS, ""), true
}

func formatSlackChannelURI(teamID, channelID, messageTS, threadTS string) string {
	var b strings.Builder
	b.WriteString("slack://channel?team=")
	b.WriteString(teamID)
	b.WriteString("&id=")
	b.WriteString(channelID)
	if messageTS != "" {
		b.WriteString("&message=")
		b.WriteString(messageTS)
	}
	if threadTS != "" && threadTS != messageTS {
		b.WriteString("&thread_ts=")
		b.WriteString(threadTS)
	}
	return b.String()
}

func resolveSlack(rawURL, slackURI, platform string) (Plan, error) {
	var argv []string
	switch platform {
	case "darwin":
		argv = []string{"/usr/bin/open", slackURI}
	case "linux":
		argv = []string{"xdg-open", slackURI}
	default:
		return Plan{}, fmt.Errorf("opening Slack links is not supported on %s", platform)
	}
	return Plan{
		Kind:     "slack",
		URL:      rawURL,
		Target:   slackURI,
		Commands: []Command{{Argv: argv}},
	}, nil
}

func resolveBrowser(cfg config.Open, u *url.URL, rawURL, platform string) (Plan, error) {
	host := strings.ToLower(u.Hostname())
	browser := cfg.DefaultBrowser
	userDataDir := cfg.DefaultUserDataDir
	profile := cfg.DefaultProfile

	for _, rule := range cfg.Rules {
		if matchRule(rule.Match, host, u.Path) {
			browser = firstNonEmpty(rule.Browser, cfg.DefaultBrowser)
			if rule.Browser != "" || rule.UserDataDir != "" || rule.Profile != "" {
				userDataDir = rule.UserDataDir
				profile = rule.Profile
			}
			break
		}
	}
	if strings.TrimSpace(browser) == "" {
		return Plan{}, errors.New("no browser configured; set open.default_browser in personal Tell config")
	}
	lower := strings.ToLower(strings.TrimSpace(browser))
	if lower == "tell" || lower == "tell.app" || lower == "com.brettinternet.tell" || strings.HasSuffix(lower, "/tell.app") {
		return Plan{}, errors.New("refusing to open URL with Tell itself")
	}

	var argv []string
	switch platform {
	case "darwin":
		if userDataDir != "" || profile != "" {
			argv = []string{"/usr/bin/open", "-n", "-a", browser, "--args"}
			if userDataDir != "" {
				argv = append(argv, "--user-data-dir="+userDataDir)
			}
			if profile != "" {
				argv = append(argv, "--profile-directory="+profile)
			}
			argv = append(argv, rawURL)
		} else {
			argv = []string{"/usr/bin/open", "-a", browser, rawURL}
		}
	case "linux":
		argv = []string{browser}
		if userDataDir != "" {
			argv = append(argv, "--user-data-dir="+userDataDir)
		}
		if profile != "" {
			argv = append(argv, "--profile-directory="+profile)
		}
		argv = append(argv, rawURL)
	default:
		return Plan{}, fmt.Errorf("opening browser URLs is not supported on %s", platform)
	}

	target := browser
	if userDataDir != "" {
		target += " (" + filepath.Base(userDataDir) + ")"
	} else if profile != "" {
		target += " (" + profile + ")"
	}
	return Plan{
		Kind:     "browser",
		URL:      rawURL,
		Target:   target,
		Commands: []Command{{Argv: argv}},
	}, nil
}

func matchRule(m config.OpenMatch, host, path string) bool {
	if !matchAnyHost(m.Hosts, host) {
		return false
	}
	if len(m.PathPrefixes) == 0 {
		return true
	}
	for _, prefix := range m.PathPrefixes {
		if strings.HasSuffix(prefix, "/") {
			if strings.HasPrefix(path, prefix) {
				return true
			}
		} else if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
}

func matchAnyHost(patterns []string, host string) bool {
	for _, pattern := range patterns {
		if suffix, wildcard := strings.CutPrefix(pattern, "*."); wildcard {
			if strings.HasSuffix(host, "."+suffix) {
				return true
			}
		} else if host == pattern {
			return true
		}
	}
	return false
}

// Execute resolves and runs the planned argv commands for rawURL.
func Execute(ctx context.Context, timeout time.Duration, cfg config.Open, rawURL, platform string) (Plan, error) {
	plan, err := Resolve(cfg, rawURL, platform)
	if err != nil {
		return Plan{}, err
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	for _, command := range plan.Commands {
		if len(command.Argv) == 0 {
			continue
		}
		cmd := exec.CommandContext(ctx, command.Argv[0], command.Argv[1:]...)
		cmd.Stdin = nil
		if out, err := cmd.CombinedOutput(); err != nil {
			msg := strings.TrimSpace(string(out))
			if msg != "" && len(msg) <= 200 {
				return plan, fmt.Errorf("%s failed: %s", filepath.Base(command.Argv[0]), msg)
			}
			return plan, fmt.Errorf("%s failed: %w", filepath.Base(command.Argv[0]), err)
		}
	}
	return plan, nil
}

func splitPath(p string) []string {
	trimmed := strings.Trim(p, "/")
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "/")
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
