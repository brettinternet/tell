package listen

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/brettinternet/tell/internal/config"
)

const pushoverTestSecret = "pushover-callback-secret-sentinel-value"

func pushoverHMAC(key, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(key))
	return hex.EncodeToString(mac.Sum(nil))
}

func pushoverForm(receipt, acknowledged string) string {
	v := url.Values{}
	if receipt != "" {
		v.Set("receipt", receipt)
	}
	if acknowledged != "" {
		v.Set("acknowledged", acknowledged)
	}
	v.Set("acknowledged_at", "1760000000")
	v.Set("acknowledged_by", "uQiRzpo4DXghDmr9QzzfQu27cmVRsG")
	v.Set("acknowledged_by_device", "phone")
	return v.Encode()
}

// Valid Pushover callbacks verify the path HMAC in constant time, admit the
// standard envelope, deduplicate by receipt ID (200 on duplicate), and trigger
// matching listen.routes run actions with callback_secret_env stripped.
func TestPushoverCallbackAdmitsDeduplicatesAndRunsAction(t *testing.T) {
	addr := reserveLoopbackAddr(t)
	dir := t.TempDir()
	outFile := filepath.Join(dir, "action.out")
	script := filepath.Join(dir, "ack.sh")
	scriptBody := "#!/bin/sh\n" +
		"cat >> " + outFile + "\n" +
		"printf '\\nENV_SECRET=%s\\n' \"${TELL_PUSHOVER_CALLBACK_SECRET:-}\" >> " + outFile + "\n"
	if err := os.WriteFile(script, []byte(scriptBody), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("TELL_PUSHOVER_CALLBACK_SECRET", pushoverTestSecret)
	cfg := config.Config{
		Project: dir,
		Timeout: "5s",
		Listen: config.Listen{
			Pushover: &config.ListenPushover{CallbackSecretEnv: "TELL_PUSHOVER_CALLBACK_SECRET"},
			HTTP:     &config.HTTP{Addr: addr},
			Routes: []config.Route{
				{
					Name:   "ack-incident",
					Source: "pushover",
					Type:   "acknowledged",
					Run:    []string{script},
				},
			},
		},
	}
	executor := NewExecutor(cfg, dir)
	defer func() {
		executor.Stop()
		executor.Wait()
	}()

	ctx, cancel := context.WithCancel(context.Background())
	var diagnostics capture
	done := make(chan error, 1)
	go func() {
		done <- Capture(ctx, CaptureOptions{
			Sources: []SourceOptions{{
				Name:   "pushover",
				Secret: pushoverTestSecret,
				Addr:   addr,
			}},
			Out: io.Discard,
			Err: &diagnostics,
			OnEvent: func(event Envelope, report func(string, string, string), w io.Writer) {
				matched := Matches(cfg.Listen.Routes, event)
				if len(matched) == 0 {
					report("", "no_match", "")
					return
				}
				for _, route := range matched {
					if !executor.SubmitWithWriter(route, event, report, w) {
						report(route.Name, "not_sent", "busy")
					}
				}
			},
		})
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("pushover listener did not stop")
		}
	}()

	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(diagnostics.text(), "source=pushover outcome=connected") && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !strings.Contains(diagnostics.text(), "source=pushover outcome=connected") {
		t.Fatalf("pushover source did not connect: %s", diagnostics.text())
	}

	key := "inc-aabbccdd"
	sig := pushoverHMAC(key, pushoverTestSecret)
	receiptID := "rAckReceipt001"
	form := pushoverForm(receiptID, "1")
	endpoint := "http://" + addr + "/pushover/" + key + "/" + sig

	client := &http.Client{Timeout: 2 * time.Second}
	req, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(form))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted || len(body) != 0 {
		t.Fatalf("valid callback status=%d body=%q, want 202 empty", resp.StatusCode, body)
	}

	// Duplicate receipt must return 200 body-free and not re-run the action.
	dupReq, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(form))
	if err != nil {
		t.Fatal(err)
	}
	dupReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	dupResp, err := client.Do(dupReq)
	if err != nil {
		t.Fatal(err)
	}
	dupBody, _ := io.ReadAll(dupResp.Body)
	_ = dupResp.Body.Close()
	if dupResp.StatusCode != http.StatusOK || len(dupBody) != 0 {
		t.Fatalf("duplicate callback status=%d body=%q, want 200 empty", dupResp.StatusCode, dupBody)
	}

	deadline = time.Now().Add(2 * time.Second)
	for !strings.Contains(diagnostics.text(), `route="ack-incident" outcome=accepted`) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !strings.Contains(diagnostics.text(), `route="ack-incident" outcome=accepted`) {
		t.Fatalf("action did not complete: %s", diagnostics.text())
	}

	rawOut, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawOut)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected action to run once (2 lines), got %d: %q", len(lines), string(rawOut))
	}
	var got Envelope
	if err := json.Unmarshal([]byte(lines[0]), &got); err != nil {
		t.Fatalf("invalid envelope JSON on action stdin: %v (%q)", err, lines[0])
	}
	if got.SchemaVersion != 1 || got.Source != "pushover" || got.Type != "acknowledged" || got.ID != receiptID {
		t.Fatalf("unexpected envelope metadata: %+v", got)
	}
	var gotKey, gotReceipt, gotAt, gotBy, gotDev string
	var gotAck bool
	_ = json.Unmarshal(got.Data["key"], &gotKey)
	_ = json.Unmarshal(got.Data["receipt"], &gotReceipt)
	_ = json.Unmarshal(got.Data["acknowledged"], &gotAck)
	_ = json.Unmarshal(got.Data["acknowledged_at"], &gotAt)
	_ = json.Unmarshal(got.Data["acknowledged_by"], &gotBy)
	_ = json.Unmarshal(got.Data["acknowledged_by_device"], &gotDev)
	if gotKey != key || gotReceipt != receiptID || !gotAck || gotAt != "1760000000" || gotBy != "uQiRzpo4DXghDmr9QzzfQu27cmVRsG" || gotDev != "phone" {
		t.Fatalf("unexpected envelope data: %s", lines[0])
	}
	if lines[1] != "ENV_SECRET=" {
		t.Fatalf("callback secret leaked into child env: %q", lines[1])
	}
}

// Invalid/missing HMACs must be rejected with 401 before body parsing, execute
// no actions, and emit diagnostics containing no secret, HMAC, key, URL path,
// receipt, or body text.
func TestPushoverCallbackRejectsInvalidAuthAndMalformedPayloadsSafely(t *testing.T) {
	addr := reserveLoopbackAddr(t)
	ctx, cancel := context.WithCancel(context.Background())
	var diagnostics capture
	admitted := 0
	var mu sync.Mutex
	done := make(chan error, 1)
	go func() {
		done <- Capture(ctx, CaptureOptions{
			Sources: []SourceOptions{{
				Name:   "pushover",
				Secret: pushoverTestSecret,
				Addr:   addr,
			}},
			Out: io.Discard,
			Err: &diagnostics,
			OnEvent: func(Envelope, func(string, string, string), io.Writer) {
				mu.Lock()
				admitted++
				mu.Unlock()
			},
		})
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("pushover listener did not stop")
		}
	}()

	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(diagnostics.text(), "source=pushover outcome=connected") && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}

	key := "inc-secretkey99"
	validSig := pushoverHMAC(key, pushoverTestSecret)
	wrongSig := pushoverHMAC(key, "wrong-secret")
	sentinelReceipt := "rSensitiveReceiptXYZ"
	sentinelBody := "receipt=" + sentinelReceipt + "&acknowledged=1&extra=body-sentinel-text"

	client := &http.Client{Timeout: 2 * time.Second}
	cases := []struct {
		name        string
		method      string
		path        string
		contentType string
		body        string
		wantStatus  int
		wantDiag    string
	}{
		{
			name:        "wrong hmac before body parse",
			method:      http.MethodPost,
			path:        "/pushover/" + key + "/" + wrongSig,
			contentType: "text/plain", // intentionally wrong to prove HMAC is checked first
			body:        sentinelBody,
			wantStatus:  http.StatusUnauthorized,
			wantDiag:    "source=pushover outcome=rejected reason=invalid_signature",
		},
		{
			name:        "missing hmac segment",
			method:      http.MethodPost,
			path:        "/pushover/" + key,
			contentType: "application/x-www-form-urlencoded",
			body:        sentinelBody,
			wantStatus:  http.StatusUnauthorized,
			wantDiag:    "source=pushover outcome=rejected reason=invalid_signature",
		},
		{
			name:        "non-hex hmac",
			method:      http.MethodPost,
			path:        "/pushover/" + key + "/not-a-valid-hmac",
			contentType: "application/x-www-form-urlencoded",
			body:        sentinelBody,
			wantStatus:  http.StatusUnauthorized,
			wantDiag:    "source=pushover outcome=rejected reason=invalid_signature",
		},
		{
			name:        "method not allowed",
			method:      http.MethodGet,
			path:        "/pushover/" + key + "/" + validSig,
			contentType: "application/x-www-form-urlencoded",
			body:        "",
			wantStatus:  http.StatusMethodNotAllowed,
			wantDiag:    "source=pushover outcome=rejected reason=method_not_allowed",
		},
		{
			name:        "wrong content type",
			method:      http.MethodPost,
			path:        "/pushover/" + key + "/" + validSig,
			contentType: "application/json",
			body:        `{"receipt":"` + sentinelReceipt + `","acknowledged":1}`,
			wantStatus:  http.StatusUnsupportedMediaType,
			wantDiag:    "source=pushover outcome=rejected reason=malformed_payload",
		},
		{
			name:        "missing receipt",
			method:      http.MethodPost,
			path:        "/pushover/" + key + "/" + validSig,
			contentType: "application/x-www-form-urlencoded",
			body:        "acknowledged=1",
			wantStatus:  http.StatusBadRequest,
			wantDiag:    "source=pushover outcome=rejected reason=malformed_payload",
		},
		{
			name:        "acknowledged not 1",
			method:      http.MethodPost,
			path:        "/pushover/" + key + "/" + validSig,
			contentType: "application/x-www-form-urlencoded",
			body:        "receipt=" + sentinelReceipt + "&acknowledged=0",
			wantStatus:  http.StatusBadRequest,
			wantDiag:    "source=pushover outcome=rejected reason=malformed_payload",
		},
		{
			name:        "extra path segment",
			method:      http.MethodPost,
			path:        "/pushover/" + key + "/" + validSig + "/extra",
			contentType: "application/x-www-form-urlencoded",
			body:        sentinelBody,
			wantStatus:  http.StatusNotFound,
		},
	}

	for _, tc := range cases {
		req, err := http.NewRequest(tc.method, "http://"+addr+tc.path, strings.NewReader(tc.body))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if tc.contentType != "" {
			req.Header.Set("Content-Type", tc.contentType)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		respBody, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != tc.wantStatus || len(respBody) != 0 {
			t.Errorf("%s: status=%d body=%q, want %d empty", tc.name, resp.StatusCode, respBody, tc.wantStatus)
		}
		if tc.wantDiag != "" {
			waitUntil := time.Now().Add(time.Second)
			for !strings.Contains(diagnostics.text(), tc.wantDiag) && time.Now().Before(waitUntil) {
				time.Sleep(time.Millisecond)
			}
			if !strings.Contains(diagnostics.text(), tc.wantDiag) {
				t.Errorf("%s: missing diagnostic %q in %q", tc.name, tc.wantDiag, diagnostics.text())
			}
		}
	}

	mu.Lock()
	gotAdmitted := admitted
	mu.Unlock()
	if gotAdmitted != 0 {
		t.Fatalf("rejected requests admitted %d events", gotAdmitted)
	}

	diag := diagnostics.text()
	for _, sensitive := range []string{pushoverTestSecret, validSig, wrongSig, key, "/pushover/", sentinelReceipt, "body-sentinel-text"} {
		if strings.Contains(diag, sensitive) {
			t.Fatalf("diagnostics leaked %q: %s", sensitive, diag)
		}
	}
}

// Selecting github and pushover together shares one listen.http.addr via the
// TELL-62 router and dispatches both paths concurrently.
func TestGitHubAndPushoverShareLoopbackHTTPRouter(t *testing.T) {
	addr := reserveLoopbackAddr(t)
	ctx, cancel := context.WithCancel(context.Background())
	var diagnostics capture
	events := make(chan Envelope, 4)
	done := make(chan error, 1)
	go func() {
		done <- Capture(ctx, CaptureOptions{
			Sources: []SourceOptions{
				{Name: "github", Secret: githubTestSecret, Addr: addr, RepositoryIDs: []int64{42}},
				{Name: "pushover", Secret: pushoverTestSecret, Addr: addr},
			},
			Out: io.Discard,
			Err: &diagnostics,
			OnEvent: func(event Envelope, _ func(string, string, string), _ io.Writer) {
				events <- event
			},
		})
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("shared listener did not stop")
		}
	}()

	deadline := time.Now().Add(2 * time.Second)
	for (!strings.Contains(diagnostics.text(), "source=github outcome=connected") ||
		!strings.Contains(diagnostics.text(), "source=pushover outcome=connected")) && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !strings.Contains(diagnostics.text(), "source=github outcome=connected") ||
		!strings.Contains(diagnostics.text(), "source=pushover outcome=connected") {
		t.Fatalf("both HTTP sources did not connect: %s", diagnostics.text())
	}

	client := &http.Client{Timeout: 2 * time.Second}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		body := githubBody(42, "opened")
		req, err := http.NewRequest(http.MethodPost, "http://"+addr+githubPath, strings.NewReader(body))
		if err != nil {
			t.Errorf("github request: %v", err)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-GitHub-Delivery", githubTestID)
		req.Header.Set("X-GitHub-Event", "pull_request")
		req.Header.Set("X-Hub-Signature-256", githubHMAC(body, githubTestSecret))
		resp, err := client.Do(req)
		if err != nil {
			t.Errorf("github post: %v", err)
			return
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusAccepted {
			t.Errorf("github status=%d, want 202", resp.StatusCode)
		}
	}()
	go func() {
		defer wg.Done()
		key := "inc-shared001"
		sig := pushoverHMAC(key, pushoverTestSecret)
		req, err := http.NewRequest(http.MethodPost, "http://"+addr+"/pushover/"+key+"/"+sig, strings.NewReader(pushoverForm("rShared01", "1")))
		if err != nil {
			t.Errorf("pushover request: %v", err)
			return
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := client.Do(req)
		if err != nil {
			t.Errorf("pushover post: %v", err)
			return
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusAccepted {
			t.Errorf("pushover status=%d, want 202", resp.StatusCode)
		}
	}()
	wg.Wait()

	seen := map[string]bool{}
	for range 2 {
		select {
		case e := <-events:
			seen[e.Source] = true
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for shared router events; got %+v", seen)
		}
	}
	if !seen["github"] || !seen["pushover"] {
		t.Fatalf("expected both github and pushover events, got %+v", seen)
	}
}
