package listen

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func reserveLoopbackAddr(t *testing.T) string {
	t.Helper()
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := probe.Addr().String()
	_ = probe.Close()
	return addr
}

func webhookTestSpec(name, addr, path string) sourceSpec {
	return sourceSpec{name: name, mount: func(router *httpRouter) error {
		return router.mount(name, addr, path, func(a *admission, receipt func(Envelope, string), readers chan struct{}) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost {
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				select {
				case readers <- struct{}{}:
					defer func() { <-readers }()
				default:
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				if a.isClosed() {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				id := r.Header.Get("X-Test-ID")
				event := Envelope{
					SchemaVersion: 1,
					Source:        name,
					Type:          "callback",
					ID:            id,
					ReceivedAt:    time.Now().UTC().Format("2006-01-02T15:04:05.000Z"),
					Data:          map[string]json.RawMessage{"path": json.RawMessage(`"` + path + `"`)},
				}
				encoded, err := json.Marshal(event)
				if err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				switch a.admit(event, append(encoded, '\n'), time.Now()) {
				case "accepted":
					receipt(event, "accepted")
					w.WriteHeader(http.StatusAccepted)
				case "duplicate":
					receipt(event, "duplicate")
					w.WriteHeader(http.StatusOK)
				default:
					w.WriteHeader(http.StatusServiceUnavailable)
				}
			})
		})
	}}
}

// Two HTTP webhook sources selected together must share one loopback listener
// on listen.http.addr, dispatch concurrently to their mounted paths, reject
// unknown/encoded paths with body-free 404s, and shut down cleanly.
func TestSharedHTTPRouterDispatchesMultipleRoutesAndRejectsUnknownPaths(t *testing.T) {
	addr := reserveLoopbackAddr(t)
	ghSpec, err := githubSpec(SourceOptions{
		Name:          "github",
		Secret:        githubTestSecret,
		Addr:          addr,
		RepositoryIDs: []int64{42},
	})
	if err != nil {
		t.Fatal(err)
	}
	secondSpec := webhookTestSpec("second", addr, "/second")

	ctx, cancel := context.WithCancel(context.Background())
	var diagnostics capture
	events := make(chan Envelope, 4)
	done := make(chan error, 1)
	go func() {
		done <- runSources(ctx, CaptureOptions{
			Out: io.Discard,
			Err: &diagnostics,
			OnEvent: func(event Envelope, _ func(string, string, string), _ io.Writer) {
				events <- event
			},
		}, []sourceSpec{ghSpec, secondSpec})
	}()
	stopped := false
	defer func() {
		if stopped {
			return
		}
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("shared HTTP router did not stop")
		}
	}()

	deadline := time.Now().Add(2 * time.Second)
	for (!strings.Contains(diagnostics.text(), "source=github outcome=connected") ||
		!strings.Contains(diagnostics.text(), "source=second outcome=connected")) && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !strings.Contains(diagnostics.text(), "source=github outcome=connected") ||
		!strings.Contains(diagnostics.text(), "source=second outcome=connected") {
		t.Fatalf("both HTTP sources did not report connected: %s", diagnostics.text())
	}

	client := &http.Client{Timeout: 2 * time.Second}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		body := githubBody(42, "opened")
		req, reqErr := http.NewRequest(http.MethodPost, "http://"+addr+githubPath, strings.NewReader(body))
		if reqErr != nil {
			t.Errorf("github request: %v", reqErr)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-GitHub-Delivery", githubTestID)
		req.Header.Set("X-GitHub-Event", "pull_request")
		req.Header.Set("X-Hub-Signature-256", githubHMAC(body, githubTestSecret))
		resp, doErr := client.Do(req)
		if doErr != nil {
			t.Errorf("github post: %v", doErr)
			return
		}
		defer resp.Body.Close()
		respBody, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusAccepted || len(respBody) != 0 {
			t.Errorf("github status=%d body=%q", resp.StatusCode, respBody)
		}
	}()
	go func() {
		defer wg.Done()
		req, reqErr := http.NewRequest(http.MethodPost, "http://"+addr+"/second", nil)
		if reqErr != nil {
			t.Errorf("second request: %v", reqErr)
			return
		}
		req.Header.Set("X-Test-ID", "second-1")
		resp, doErr := client.Do(req)
		if doErr != nil {
			t.Errorf("second post: %v", doErr)
			return
		}
		defer resp.Body.Close()
		respBody, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusAccepted || len(respBody) != 0 {
			t.Errorf("second status=%d body=%q", resp.StatusCode, respBody)
		}
	}()
	wg.Wait()

	received := map[string]string{}
	for range 2 {
		select {
		case event := <-events:
			received[event.Source] = event.ID
		case <-time.After(2 * time.Second):
			t.Fatalf("expected 2 dispatched events, got %v", received)
		}
	}
	if received["github"] != githubTestID || received["second"] != "second-1" {
		t.Fatalf("unexpected dispatched events: %v", received)
	}

	// Unknown, suffix, and percent-encoded paths must return body-free 404.
	for _, rawTarget := range []string{"/unknown", "/github/extra", "/%67ithub", "/second/"} {
		conn, err := net.DialTimeout("tcp", addr, time.Second)
		if err != nil {
			t.Fatalf("dial %s: %v", rawTarget, err)
		}
		_, err = io.WriteString(conn, "POST "+rawTarget+" HTTP/1.1\r\nHost: localhost\r\nContent-Length: 0\r\n\r\n")
		if err != nil {
			_ = conn.Close()
			t.Fatalf("write %s: %v", rawTarget, err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodPost})
		_ = conn.Close()
		if err != nil {
			t.Fatalf("read %s: %v", rawTarget, err)
		}
		respBody, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusNotFound || len(respBody) != 0 {
			t.Fatalf("%s: status=%d body=%q, want body-free 404", rawTarget, resp.StatusCode, respBody)
		}
	}

	// Unsupported method on mounted route returns body-free 405.
	getResp, err := client.Get("http://" + addr + "/second")
	if err != nil {
		t.Fatal(err)
	}
	getBody, _ := io.ReadAll(getResp.Body)
	_ = getResp.Body.Close()
	if getResp.StatusCode != http.StatusMethodNotAllowed || len(getBody) != 0 {
		t.Fatalf("GET /second: status=%d body=%q, want body-free 405", getResp.StatusCode, getBody)
	}

	cancel()
	select {
	case err := <-done:
		stopped = true
		if err != nil {
			t.Fatalf("shared router returned error on shutdown: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("shared router did not stop after cancel")
	}

	if !strings.Contains(diagnostics.text(), "source=github outcome=stopped") ||
		!strings.Contains(diagnostics.text(), "source=second outcome=stopped") {
		t.Fatalf("missing stopped receipts: %s", diagnostics.text())
	}

	// Listener must be released immediately after shutdown.
	rebound, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("shared listener was not released after shutdown: %v", err)
	}
	_ = rebound.Close()
}

// If a second HTTP source fails to mount (duplicate path or conflicting addr)
// or a sibling source fails prepare(), the shared router must close its bound
// listener immediately.
func TestSharedHTTPRouterReleasesListenerOnMountOrPrepareFailure(t *testing.T) {
	t.Run("duplicate_path", func(t *testing.T) {
		addr := reserveLoopbackAddr(t)
		first := webhookTestSpec("first", addr, "/shared")
		dup := webhookTestSpec("dup", addr, "/shared")
		diag := &capture{}
		if err := runSources(context.Background(), CaptureOptions{Out: io.Discard, Err: diag}, []sourceSpec{first, dup}); err == nil {
			t.Fatal("expected duplicate path mount failure")
		}
		rebound, err := net.Listen("tcp", addr)
		if err != nil {
			t.Fatalf("listener leaked after duplicate path failure: %v", err)
		}
		_ = rebound.Close()
	})

	t.Run("conflicting_addr", func(t *testing.T) {
		addr1 := reserveLoopbackAddr(t)
		addr2 := reserveLoopbackAddr(t)
		first := webhookTestSpec("first", addr1, "/one")
		second := webhookTestSpec("second", addr2, "/two")
		diag := &capture{}
		if err := runSources(context.Background(), CaptureOptions{Out: io.Discard, Err: diag}, []sourceSpec{first, second}); err == nil {
			t.Fatal("expected conflicting addr mount failure")
		}
		rebound, err := net.Listen("tcp", addr1)
		if err != nil {
			t.Fatalf("listener leaked after conflicting addr failure: %v", err)
		}
		_ = rebound.Close()
	})

	t.Run("sibling_prepare_failure", func(t *testing.T) {
		addr := reserveLoopbackAddr(t)
		first := webhookTestSpec("first", addr, "/one")
		second := webhookTestSpec("second", addr, "/two")
		failing := sourceSpec{name: "third", prepare: func() (preparedSource, error) {
			return preparedSource{}, errors.New("third source prepare failed")
		}}
		diag := &capture{}
		if err := runSources(context.Background(), CaptureOptions{Out: io.Discard, Err: diag}, []sourceSpec{first, second, failing}); err == nil {
			t.Fatal("expected sibling prepare failure")
		}
		rebound, err := net.Listen("tcp", addr)
		if err != nil {
			t.Fatalf("listener leaked after sibling prepare failure: %v", err)
		}
		_ = rebound.Close()
	})
}

func TestValidLoopbackAddrRejectsNonLoopbackAndInvalidPorts(t *testing.T) {
	for _, bad := range []string{"0.0.0.0:8080", "localhost:8080", "127.0.0.1:0", "127.0.0.1:08080", "192.168.1.10:8080", "[::]:8080", "not-an-addr"} {
		if err := validLoopbackAddr(bad); err == nil {
			t.Fatalf("validLoopbackAddr(%q) unexpectedly succeeded", bad)
		}
	}
	for _, good := range []string{"127.0.0.1:8080", "[::1]:8080"} {
		if err := validLoopbackAddr(good); err != nil {
			t.Fatalf("validLoopbackAddr(%q) failed: %v", good, err)
		}
	}
}
