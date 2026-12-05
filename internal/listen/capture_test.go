package listen

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// Production runSources must emit Slack's recognized fatal reason codes rather
// than collapsing them into source_failed, while unrecognized errors still fall
// back to source_failed without leaking sensitive text.
func TestRunSourcesEmitsSlackFatalReasons(t *testing.T) {
	for _, reason := range []string{"invalid_auth", "missing_scope", "token_revoked"} {
		t.Run(reason, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"ok":false,"error":%q,"detail":"secret-token-value"}`, reason)
			}))
			defer server.Close()
			diag := &capture{}
			err := runSources(context.Background(), CaptureOptions{Out: io.Discard, Err: diag}, []sourceSpec{
				slackSpec(SourceOptions{Name: "slack", Token: "secret-app-token", Timeout: time.Second}, fixtureTransport(server)),
			})
			if err == nil {
				t.Fatalf("%s: expected fatal error", reason)
			}
			want := "tell listen: source=slack outcome=failed reason=" + reason + "\n"
			if !strings.Contains(diag.text(), want) {
				t.Fatalf("diagnostics = %q, want %q", diag.text(), want)
			}
			if strings.Contains(diag.text(), "source_failed") || strings.Contains(diag.text(), "secret-") {
				t.Fatalf("unexpected fallback or leak in diagnostics: %q", diag.text())
			}
		})
	}

	t.Run("link_disabled", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		var server *httptest.Server
		server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/open" {
				fmt.Fprintf(w, `{"ok":true,"url":%q}`, "ws"+strings.TrimPrefix(server.URL, "http")+"/socket?ticket=secret-ticket")
				return
			}
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer conn.CloseNow()
			_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"disconnect","reason":"link_disabled","debug_info":{"host":"secret-host"}}`))
			_, _, _ = conn.Read(ctx)
		}))
		defer server.Close()
		diag := &capture{}
		err := runSources(ctx, CaptureOptions{Out: io.Discard, Err: diag}, []sourceSpec{
			slackSpec(SourceOptions{Name: "slack", Token: "secret-app-token", Timeout: time.Second}, fixtureTransport(server)),
		})
		if err == nil {
			t.Fatal("link_disabled: expected fatal error")
		}
		want := "tell listen: source=slack outcome=failed reason=link_disabled\n"
		if !strings.Contains(diag.text(), want) {
			t.Fatalf("diagnostics = %q, want %q", diag.text(), want)
		}
		if strings.Contains(diag.text(), "source_failed") || strings.Contains(diag.text(), "secret-") {
			t.Fatalf("unexpected fallback or leak in diagnostics: %q", diag.text())
		}
	})

	t.Run("unrecognized_error_falls_back_to_source_failed", func(t *testing.T) {
		diag := &capture{}
		spec := sourceSpec{name: "custom", prepare: func() (preparedSource, error) {
			return preparedSource{
				name: "custom",
				run: func(context.Context, *admission, func(Envelope, string)) error {
					return errors.New("raw secret-payload failure")
				},
			}, nil
		}}
		if err := runSources(context.Background(), CaptureOptions{Out: io.Discard, Err: diag}, []sourceSpec{spec}); err == nil {
			t.Fatal("expected error")
		}
		want := "tell listen: source=custom outcome=failed reason=source_failed\n"
		if !strings.Contains(diag.text(), want) || strings.Contains(diag.text(), "secret-payload") {
			t.Fatalf("diagnostics = %q", diag.text())
		}
	})
}

// If a later source fails during prepare(), every previously prepared source
// must immediately release its bound listeners/resources.
func TestPrepareFailureReleasesPreviouslyBoundListener(t *testing.T) {
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := probe.Addr().String()
	_ = probe.Close()

	ghSpec, err := githubSpec(SourceOptions{
		Name:          "github",
		Secret:        "webhook-secret",
		Addr:          addr,
		RepositoryIDs: []int64{42},
	})
	if err != nil {
		t.Fatal(err)
	}
	failingSpec := sourceSpec{name: "second", prepare: func() (preparedSource, error) {
		return preparedSource{}, errors.New("second source bind failed")
	}}

	diag := &capture{}
	if err := runSources(context.Background(), CaptureOptions{Out: io.Discard, Err: diag}, []sourceSpec{ghSpec, failingSpec}); err == nil {
		t.Fatal("expected prepare failure")
	}

	// If githubSpec leaked its net.Listener, re-binding addr fails with EADDRINUSE.
	rebound, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("previously bound listener was not released after prepare failure: %v", err)
	}
	_ = rebound.Close()
}
