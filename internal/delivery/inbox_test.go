package delivery

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/brettinternet/tell/internal/config"
)

const inboxTestToken = "inbox-bearer-token-sentinel-value"

type inboxRequest struct {
	method, path, auth, contentType string
	payload                         map[string]any
}

func fakeInbox(t *testing.T, handler http.HandlerFunc) (string, func() []inboxRequest) {
	t.Helper()
	var mu sync.Mutex
	var requests []inboxRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var payload map[string]any
		_ = json.Unmarshal(raw, &payload)
		mu.Lock()
		requests = append(requests, inboxRequest{
			method:      r.Method,
			path:        r.URL.Path,
			auth:        r.Header.Get("Authorization"),
			contentType: r.Header.Get("Content-Type"),
			payload:     payload,
		})
		mu.Unlock()
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	t.Setenv("INBOX_TOKEN", inboxTestToken)
	return server.URL, func() []inboxRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]inboxRequest(nil), requests...)
	}
}

func inboxConfig(settings config.Inbox) config.Config {
	if settings.TokenEnv == "" {
		settings.TokenEnv = "INBOX_TOKEN"
	}
	return config.Config{
		Project: "/Users/me/dev/my-repo",
		Timeout: "300ms",
		Secrets: config.Secrets{Policy: "redact"},
		Notify:  config.Notify{Via: "inbox"},
		Inbox:   settings,
	}
}

func assertNoInboxLeak(t *testing.T, result *Result, extra ...string) {
	t.Helper()
	data, _ := json.Marshal(result)
	text := string(data)
	secrets := append([]string{inboxTestToken, "body-sentinel", "raw-response-sentinel", "127.0.0.1"}, extra...)
	for _, secret := range secrets {
		if secret != "" && strings.Contains(text, secret) {
			t.Fatalf("leaked %q in result: %s", secret, text)
		}
	}
}

// Payload mapping must keep summaries unique for Agent Inbox dedup when title
// defaults to the project basename, bound UTF-16 lengths while preserving URLs,
// redact secrets, and map Tell level/type to urgency/kind.
func TestInboxPayloadMappingAndRedaction(t *testing.T) {
	baseURL, requests := fakeInbox(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"accepted":true,"event_id":"evt_1","deduplicated":false}`))
	})
	t.Setenv("HERDR_WORKSPACE_ID", "")
	t.Setenv("HERDR_TAB_ID", "")
	t.Setenv("HERDR_PANE_ID", "")
	t.Setenv("HERDR_AGENT_NAME", "")

	// Default title must NOT collapse summary to "my-repo".
	cfg := inboxConfig(config.Inbox{URL: baseURL, Machine: "work-a"})
	result := Notify(context.Background(), cfg, Message{
		Title:         "my-repo",
		TitleExplicit: false,
		Body:          "Tests failed on main",
		Type:          "failure",
		Level:         "critical",
	}, &strings.Builder{})
	if result.ExitCode() != 0 || result.Outcome != "accepted" || len(requests()) != 1 {
		t.Fatalf("default title result=%+v reqs=%d", result, len(requests()))
	}
	got := requests()[0]
	if got.method != http.MethodPost || got.path != "/v1/events" || got.auth != "Bearer "+inboxTestToken || got.contentType != "application/json" {
		t.Fatalf("unexpected HTTP envelope: %+v", got)
	}
	if got.payload["summary"] != "Tests failed on main" || got.payload["project"] != "my-repo" || got.payload["kind"] != "alert" || got.payload["urgency"] != "high" {
		t.Fatalf("unexpected payload: %+v", got.payload)
	}
	if _, hasDetails := got.payload["details"]; hasDetails {
		t.Fatalf("single-line default-title message should omit redundant details: %+v", got.payload)
	}
	if _, hasHerdr := got.payload["herdr"]; hasHerdr {
		t.Fatalf("non-Herdr invocation must omit herdr even when machine is configured: %+v", got.payload)
	}

	// Explicit title, multi-line body with secret, emoji UTF-16 truncation, and URL preservation.
	t.Setenv("INBOX_URL_ENV", baseURL+"/v1/events/")
	cfgEnv := inboxConfig(config.Inbox{URLEnv: "INBOX_URL_ENV", Urgency: "low"})
	secretKey := "ghp_" + "aB3dE6fG9hJ2kL5mN8pQ1rS4tU7vW0xY3zA6"
	longBody := "token " + secretKey + "\n" + strings.Repeat("🚨", 2500)
	link := "https://example.com/runs/42"
	result = Notify(context.Background(), cfgEnv, Message{
		Title:         "Deploy",
		TitleExplicit: true,
		Body:          longBody,
		Type:          "success",
		Level:         "high",
		URL:           link,
	}, &strings.Builder{})
	if result.ExitCode() != 0 || result.Redactions != 1 || len(requests()) != 2 {
		t.Fatalf("explicit title result=%+v reqs=%d", result, len(requests()))
	}
	second := requests()[1]
	if second.path != "/v1/events" || second.payload["kind"] != "completed" || second.payload["urgency"] != "low" {
		t.Fatalf("override/type mapping: %+v", second)
	}
	summary, _ := second.payload["summary"].(string)
	details, _ := second.payload["details"].(string)
	if utf16Len(summary) > inboxSummaryLimit || !strings.HasPrefix(summary, "Deploy: ") {
		t.Fatalf("summary UTF-16 len=%d: %q", utf16Len(summary), summary)
	}
	if utf16Len(details) > inboxDetailsLimit || !strings.HasSuffix(details, "\n"+link) {
		t.Fatalf("details UTF-16 len=%d missing preserved link: suffix=%q", utf16Len(details), details[max(0, len(details)-60):])
	}
	if strings.Contains(summary, secretKey) || strings.Contains(details, secretKey) || !strings.Contains(summary, "[REDACTED]") {
		t.Fatalf("secret was not redacted before POST: summary=%q", summary)
	}
	assertNoInboxLeak(t, result, baseURL)
}

// Inside Herdr, valid coordinates populate the payload's herdr object with
// configured machine or "local", while malformed ambient values are dropped
// fail-open so they never cause an HTTP 400.
func TestInboxHerdrOriginCapture(t *testing.T) {
	baseURL, requests := fakeInbox(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"accepted":true}`))
	})

	t.Setenv("HERDR_WORKSPACE_ID", "wTC")
	t.Setenv("HERDR_TAB_ID", "wTC:t6")
	t.Setenv("HERDR_PANE_ID", "wTC:p2P")
	t.Setenv("HERDR_AGENT_NAME", "worker_1")
	result := Notify(context.Background(), inboxConfig(config.Inbox{URL: baseURL}), Message{Body: "ready", Type: "info"}, &strings.Builder{})
	if result.Outcome != "accepted" || len(requests()) != 1 {
		t.Fatalf("herdr capture failed: %+v", result)
	}
	herdr, _ := requests()[0].payload["herdr"].(map[string]any)
	if herdr["machine"] != "local" || herdr["workspace_id"] != "wTC" || herdr["tab_id"] != "wTC:t6" || herdr["pane_id"] != "wTC:p2P" || herdr["agent"] != "worker_1" {
		t.Fatalf("unexpected herdr object: %+v", herdr)
	}

	// Malformed tab_id/pane_id/agent are dropped fail-open while keeping valid workspace_id and configured machine.
	t.Setenv("HERDR_WORKSPACE_ID", "wAB1")
	t.Setenv("HERDR_TAB_ID", "bad tab id")
	t.Setenv("HERDR_PANE_ID", "bad pane id")
	t.Setenv("HERDR_AGENT_NAME", "bad agent/name")
	result = Notify(context.Background(), inboxConfig(config.Inbox{URL: baseURL, Machine: "work-a"}), Message{Body: "ready", Type: "info"}, &strings.Builder{})
	if result.Outcome != "accepted" || len(requests()) != 2 {
		t.Fatalf("herdr partial capture failed: %+v", result)
	}
	herdr, _ = requests()[1].payload["herdr"].(map[string]any)
	if herdr["machine"] != "work-a" || herdr["workspace_id"] != "wAB1" {
		t.Fatalf("unexpected filtered herdr: %+v", herdr)
	}
	if _, hasTab := herdr["tab_id"]; hasTab {
		t.Fatalf("malformed tab_id was not dropped: %+v", herdr)
	}
	if _, hasPane := herdr["pane_id"]; hasPane {
		t.Fatalf("malformed pane_id was not dropped: %+v", herdr)
	}
	if _, hasAgent := herdr["agent"]; hasAgent {
		t.Fatalf("malformed agent was not dropped: %+v", herdr)
	}
}

// Redirects must not be followed and must yield not_sent so cascades fall back;
// 2xx without accepted:true and post-write timeouts must yield uncertain;
// credentials, URLs, and raw bodies must never leak into diagnostics.
func TestInboxHTTPOutcomesAndNoLeaks(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		headers map[string]string
		delay   time.Duration
		outcome string
		reason  string
	}{
		{"accepted 202", http.StatusAccepted, `{"accepted":true}`, nil, 0, "accepted", ""},
		{"redirect blocked", http.StatusFound, `raw-response-sentinel`, map[string]string{"Location": "/other"}, 0, "not_sent", "invalid_config"},
		{"rate limited", http.StatusTooManyRequests, `raw-response-sentinel`, nil, 0, "not_sent", "rate_limited"},
		{"unauthorized", http.StatusUnauthorized, `raw-response-sentinel`, nil, 0, "not_sent", "invalid_config"},
		{"bad request", http.StatusBadRequest, `raw-response-sentinel`, nil, 0, "not_sent", "invalid_config"},
		{"server error", http.StatusInternalServerError, `raw-response-sentinel`, nil, 0, "failed", "provider_failure"},
		{"html 200", http.StatusOK, `<html>raw-response-sentinel</html>`, nil, 0, "uncertain", "invalid_response"},
		{"accepted false", http.StatusAccepted, `{"accepted":false}`, nil, 0, "uncertain", "invalid_response"},
		{"post-write timeout", http.StatusAccepted, `{"accepted":true}`, nil, 200 * time.Millisecond, "uncertain", "timeout"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			baseURL, requests := fakeInbox(t, func(w http.ResponseWriter, r *http.Request) {
				for k, v := range tc.headers {
					w.Header().Set(k, v)
				}
				if tc.delay > 0 {
					select {
					case <-time.After(tc.delay):
					case <-r.Context().Done():
						return
					}
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			cfg := inboxConfig(config.Inbox{URL: baseURL})
			if tc.delay > 0 {
				cfg.Timeout = "40ms"
			}
			result := Notify(context.Background(), cfg, Message{Body: "body-sentinel", Type: "info"}, &strings.Builder{})
			if result.Outcome != tc.outcome || resultReason(result) != tc.reason {
				t.Fatalf("got outcome=%q reason=%q, want %q/%q (full=%+v)", result.Outcome, resultReason(result), tc.outcome, tc.reason, result)
			}
			if hits := len(requests()); hits != 1 {
				t.Fatalf("hits = %d, want 1 (redirects or retries occurred)", hits)
			}
			assertNoInboxLeak(t, result, baseURL)
		})
	}

	// Pre-write connection refusal yields not_sent/start_failed so cascades can advance.
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL
	closed.Close()
	t.Setenv("INBOX_TOKEN", inboxTestToken)
	result := Notify(context.Background(), inboxConfig(config.Inbox{URL: closedURL}), Message{Body: "body-sentinel"}, &strings.Builder{})
	if result.Outcome != "not_sent" || resultReason(result) != "start_failed" {
		t.Fatalf("refused connection = %+v", result)
	}
	assertNoInboxLeak(t, result, closedURL)

	// Cascade advances from redirect/429 inbox step to stderr with fallback notice.
	redirURL, _ := fakeInbox(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "https://elsewhere.example")
		w.WriteHeader(http.StatusFound)
	})
	cascadeCfg := config.Config{
		Project: "/Users/me/dev/my-repo",
		Timeout: "300ms",
		Secrets: config.Secrets{Policy: "redact"},
		Notify: config.Notify{
			Via:            "inbox",
			Steps:          []config.NotifyStep{{Via: "inbox", Inbox: config.Inbox{URL: redirURL, TokenEnv: "INBOX_TOKEN", Machine: "work-a"}}, {Via: "stderr"}},
			FallbackNotice: "title",
		},
	}
	var stderr strings.Builder
	cascadeRes := Notify(context.Background(), cascadeCfg, Message{Body: "body-sentinel"}, &stderr)
	if cascadeRes.Outcome != "accepted" || cascadeRes.Route != "stderr" || len(cascadeRes.Attempts) != 2 || cascadeRes.Attempts[0].Label != "inbox:work-a" {
		t.Fatalf("cascade result = %+v", cascadeRes)
	}
}

// Doctor must validate inbox URL/url_env and token_env strictly offline without
// contacting the configured endpoint.
func TestInboxDoctorOfflineReadiness(t *testing.T) {
	called := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()

	t.Setenv("INBOX_TOKEN", inboxTestToken)
	t.Setenv("INBOX_URL", server.URL)
	if got := InboxReadiness(config.Inbox{URL: server.URL, TokenEnv: "INBOX_TOKEN"}); got != "ready" {
		t.Fatalf("url ready = %q", got)
	}
	if got := InboxReadiness(config.Inbox{URLEnv: "INBOX_URL", TokenEnv: "INBOX_TOKEN"}); got != "ready" {
		t.Fatalf("url_env ready = %q", got)
	}
	if called {
		t.Fatal("InboxReadiness made a network call")
	}

	t.Setenv("INBOX_TOKEN", "")
	if got := InboxReadiness(config.Inbox{URL: server.URL, TokenEnv: "INBOX_TOKEN"}); got != "missing_credentials" {
		t.Fatalf("missing token = %q", got)
	}
	t.Setenv("INBOX_TOKEN", "bad\ntoken")
	if got := InboxReadiness(config.Inbox{URL: server.URL, TokenEnv: "INBOX_TOKEN"}); got != "invalid_credentials" {
		t.Fatalf("control token = %q", got)
	}
	t.Setenv("INBOX_TOKEN", inboxTestToken)
	t.Setenv("INBOX_URL", "")
	if got := InboxReadiness(config.Inbox{URLEnv: "INBOX_URL", TokenEnv: "INBOX_TOKEN"}); got != "missing_url" {
		t.Fatalf("missing url_env = %q", got)
	}
	t.Setenv("INBOX_URL", "https://user@example.com/v1/events")
	if got := InboxReadiness(config.Inbox{URLEnv: "INBOX_URL", TokenEnv: "INBOX_TOKEN"}); got != "invalid_url" {
		t.Fatalf("userinfo url_env = %q", got)
	}
}
