package delivery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/brettinternet/tell/internal/config"
)

var inboxClient = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// Agent Inbox schema limits are enforced in UTF-16 code units (Zod .max()).
const (
	inboxSummaryLimit = 300
	inboxDetailsLimit = 4096
	inboxProjectLimit = 120
)

var (
	inboxWorkspacePattern  = regexp.MustCompile(`^w[A-Za-z0-9]{1,16}$`)
	inboxTabPattern        = regexp.MustCompile(`^w[A-Za-z0-9]{1,16}:t[A-Za-z0-9]{1,16}$`)
	inboxPanePattern       = regexp.MustCompile(`^w[A-Za-z0-9]{1,16}:p[A-Za-z0-9]{1,16}$`)
	inboxIdentifierPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
)

type inboxHerdrContext struct {
	Machine     string `json:"machine,omitempty"`
	Agent       string `json:"agent,omitempty"`
	PaneID      string `json:"pane_id,omitempty"`
	TabID       string `json:"tab_id,omitempty"`
	WorkspaceID string `json:"workspace_id,omitempty"`
}

type inboxEventPayload struct {
	Kind    string             `json:"kind"`
	Summary string             `json:"summary"`
	Details string             `json:"details,omitempty"`
	Urgency string             `json:"urgency"`
	Project string             `json:"project,omitempty"`
	Herdr   *inboxHerdrContext `json:"herdr,omitempty"`
}

type inboxResponse struct {
	Accepted bool `json:"accepted"`
}

func inboxEndpointAndToken(settings config.Inbox) (endpoint, token, reason string) {
	if settings.URL != "" && settings.URLEnv != "" {
		return "", "", "invalid_config"
	}
	rawURL := settings.URL
	if rawURL == "" {
		if settings.URLEnv == "" {
			return "", "", "invalid_config"
		}
		var ok bool
		rawURL, ok = os.LookupEnv(settings.URLEnv)
		if !ok || rawURL == "" {
			return "", "", "missing_url"
		}
	}
	normalized, err := config.NormalizeInboxEventsURL(rawURL)
	if err != nil {
		return "", "", "invalid_url"
	}
	if settings.TokenEnv == "" {
		return "", "", "missing_credentials"
	}
	token = os.Getenv(settings.TokenEnv)
	if strings.TrimSpace(token) == "" {
		return "", "", "missing_credentials"
	}
	if strings.ContainsFunc(token, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", "", "invalid_credentials"
	}
	return normalized, token, ""
}

// InboxReadiness validates Agent Inbox URL and token settings offline without
// making any network request.
func InboxReadiness(settings config.Inbox) string {
	if _, _, reason := inboxEndpointAndToken(settings); reason != "" {
		return reason
	}
	return "ready"
}

func inboxConfigFailure(reason string) *Result {
	message := "Agent Inbox configuration is invalid"
	switch reason {
	case "missing_url":
		message = "Agent Inbox URL environment variable is unset or empty"
	case "invalid_url":
		message = "Agent Inbox URL must be an absolute http or https URL without credentials, query, or fragment"
	case "missing_credentials":
		message = "Agent Inbox token environment variable is unset or empty"
	case "invalid_credentials":
		message = "Agent Inbox token environment variable contains invalid control characters"
	}
	return NewResult("inbox", "not_sent", "invalid_config", message+"; run tell doctor --via inbox")
}

func notifyInbox(ctx context.Context, timeout time.Duration, settings config.Inbox, project string, message Message) *Result {
	const route = "inbox"
	endpoint, token, reason := inboxEndpointAndToken(settings)
	if reason != "" {
		return inboxConfigFailure(reason)
	}
	payload := buildInboxPayload(settings, project, message, os.Getenv)
	encoded, err := json.Marshal(payload)
	if err != nil {
		return NewResult(route, "config", "invalid_config", "Agent Inbox payload could not be encoded")
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var wrote atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteRequest: func(httptrace.WroteRequestInfo) { wrote.Store(true) }})

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(encoded))
	if err != nil {
		return NewResult(route, "config", "invalid_config", "Agent Inbox request could not be built")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	interrupted := func(sent bool) *Result {
		reason := "cancelled"
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			reason = "timeout"
		}
		if !sent {
			return NewResult(route, "not_sent", reason, "Agent Inbox request did not start before the deadline")
		}
		return NewResult(route, "uncertain", reason, "Agent Inbox request was interrupted; it may have been delivered")
	}

	// Never return net/http error text, which embeds the request URL.
	resp, err := inboxClient.Do(req)
	if err != nil {
		switch {
		case ctx.Err() != nil:
			return interrupted(wrote.Load())
		case !wrote.Load():
			return NewResult(route, "not_sent", "start_failed", "could not connect to Agent Inbox; check network access and inbox.url")
		default:
			return NewResult(route, "uncertain", "provider_failure", "Agent Inbox connection failed after the request was sent; it may have been delivered")
		}
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		return NewResult(route, "not_sent", "rate_limited", "Agent Inbox rate limit reached")
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return NewResult(route, "not_sent", "invalid_config", "Agent Inbox endpoint returned a redirect (HTTP "+strconv.Itoa(resp.StatusCode)+"); redirects are disabled")
	case resp.StatusCode >= 400 && resp.StatusCode < 500:
		return NewResult(route, "not_sent", "invalid_config", "Agent Inbox rejected the request (HTTP "+strconv.Itoa(resp.StatusCode)+"); check inbox.url and inbox.token_env")
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		return NewResult(route, "failed", "provider_failure", "Agent Inbox reported a server error (HTTP "+strconv.Itoa(resp.StatusCode)+")")
	}

	const limit = 64 * 1024
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if ctx.Err() != nil {
		return interrupted(true)
	}
	var parsed inboxResponse
	if err != nil || len(raw) > limit || json.Unmarshal(raw, &parsed) != nil || !parsed.Accepted {
		return NewResult(route, "uncertain", "invalid_response", "Agent Inbox returned an unreadable response; delivery may have occurred")
	}
	return NewResult(route, "accepted", "", "")
}

func buildInboxPayload(settings config.Inbox, projectPath string, message Message, getenv func(string) string) inboxEventPayload {
	trimmedBody := strings.TrimSpace(message.Body)
	firstLine := firstNonEmptyLine(trimmedBody)
	trimmedTitle := strings.TrimSpace(message.Title)

	var summary string
	needDetails := message.URL != ""
	if message.TitleExplicit && trimmedTitle != "" {
		combined := trimmedTitle
		if firstLine != "" && firstLine != trimmedTitle {
			combined = trimmedTitle + ": " + firstLine
		}
		summary = truncateUTF16(combined, inboxSummaryLimit)
		if trimmedBody != firstLine || summary != combined {
			needDetails = true
		}
	} else {
		summary = truncateUTF16(firstLine, inboxSummaryLimit)
		if trimmedBody != summary {
			needDetails = true
		}
	}

	var details string
	if needDetails {
		details = buildInboxDetails(trimmedBody, message.URL)
	}

	return inboxEventPayload{
		Kind:    inboxKind(message.Type),
		Summary: summary,
		Details: details,
		Urgency: inboxUrgency(settings.Urgency, message.Level),
		Project: inboxProject(projectPath),
		Herdr:   captureInboxHerdr(getenv, settings.Machine),
	}
}

func buildInboxDetails(body, link string) string {
	if link == "" {
		return strings.TrimSpace(truncateUTF16(body, inboxDetailsLimit))
	}
	if body == "" {
		return link
	}
	urlUnits := utf16Len(link)
	if utf16Len(body)+1+urlUnits <= inboxDetailsLimit {
		return body + "\n" + link
	}
	budget := inboxDetailsLimit - 1 - urlUnits
	if budget <= 0 {
		return truncateUTF16(link, inboxDetailsLimit)
	}
	return strings.TrimSpace(truncateUTF16(body, budget)) + "\n" + link
}

func inboxKind(messageType string) string {
	switch messageType {
	case "success":
		return "completed"
	case "warning", "failure":
		return "alert"
	default:
		return "update"
	}
}

func inboxUrgency(override, level string) string {
	if override != "" {
		return override
	}
	switch level {
	case "low":
		return "low"
	case "high", "critical":
		return "high"
	default:
		return "normal"
	}
}

func inboxProject(projectPath string) string {
	if projectPath == "" {
		return ""
	}
	base := strings.TrimSpace(filepath.Base(projectPath))
	if base == "" || base == "." || base == string(filepath.Separator) {
		return ""
	}
	return strings.TrimSpace(truncateUTF16(base, inboxProjectLimit))
}

func captureInboxHerdr(getenv func(string) string, configuredMachine string) *inboxHerdrContext {
	workspace := strings.TrimSpace(getenv("HERDR_WORKSPACE_ID"))
	if !inboxWorkspacePattern.MatchString(workspace) {
		workspace = ""
	}
	tab := strings.TrimSpace(getenv("HERDR_TAB_ID"))
	if !inboxTabPattern.MatchString(tab) {
		tab = ""
	}
	pane := strings.TrimSpace(getenv("HERDR_PANE_ID"))
	if !inboxPanePattern.MatchString(pane) {
		pane = ""
	}
	agent := strings.TrimSpace(getenv("HERDR_AGENT_NAME"))
	if !inboxIdentifierPattern.MatchString(agent) {
		agent = ""
	}
	if workspace == "" && tab == "" && pane == "" && agent == "" {
		return nil
	}
	machine := strings.TrimSpace(configuredMachine)
	if !inboxIdentifierPattern.MatchString(machine) {
		machine = "local"
	}
	return &inboxHerdrContext{
		Machine:     machine,
		Agent:       agent,
		PaneID:      pane,
		TabID:       tab,
		WorkspaceID: workspace,
	}
}

func firstNonEmptyLine(text string) string {
	for line := range strings.SplitSeq(text, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimmed
		}
	}
	return strings.TrimSpace(text)
}

func utf16RuneLen(r rune) int {
	if r > 0xffff {
		return 2
	}
	return 1
}

func utf16Len(text string) int {
	total := 0
	for _, r := range text {
		total += utf16RuneLen(r)
	}
	return total
}

// truncateUTF16 bounds text to limit UTF-16 code units (matching JavaScript/Zod
// string length) on a rune boundary, appending truncationMarker when shortened.
func truncateUTF16(text string, limit int) string {
	if utf16Len(text) <= limit {
		return text
	}
	markerUnits := len(truncationMarker)
	if limit <= markerUnits {
		return truncationMarker[:max(limit, 0)]
	}
	budget := limit - markerUnits
	used := 0
	cut := 0
	for i, r := range text {
		width := utf16RuneLen(r)
		if used+width > budget {
			break
		}
		used += width
		cut = i + utf8.RuneLen(r)
	}
	return text[:cut] + truncationMarker
}
