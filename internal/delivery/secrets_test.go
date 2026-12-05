package delivery

import (
	"errors"
	"strings"
	"testing"
)

// Catches broken regexes, invalid secretGroup indices, unsupported filter
// syntax, or bad component windows after updating embedded gitleaks.toml.
func TestSecretScannerEmbeddedRulesCompile(t *testing.T) {
	scanner, err := defaultSecretScanner()
	if err != nil {
		t.Fatalf("compile embedded secret rules: %v", err)
	}
	if len(scanner.rules) < 400 {
		t.Fatalf("expected full embedded rule set, got %d rules", len(scanner.rules))
	}
	if scanner.prefilter == nil {
		t.Fatal("expected keyword prefilter to be compiled")
	}
}

// Catches regressions in keyword prefiltering, entropy thresholds, global and
// per-rule allowlist filters, multi-part component proximity, and inline
// opt-out comment resistance.
func TestSecretScannerDetectionAndFilters(t *testing.T) {
	ghToken := "ghp_" + "aB3dE6fG9hJ2kL5mN8pQ1rS4tU7vW0xY3zA6"
	genericVal := "k9X2mP7q" + "R4vW8zB3nL6jT1fH5cD0yG"
	awsKeyID := "AKIA" + "J4K6M2N5P7Q3R2S5"
	awsVal := "wJalrXUtnFEMI/" + "K7MDENG/bPxRfiCYz9K4mQ2nP8"

	t.Run("clean messages stay untouched", func(t *testing.T) {
		for _, body := range []string{
			"Build finished in 12s",
			"api_key=$API_KEY",
			"api_key=${API_KEY}",
			"token=true",
			"api_key=aaaaaaaaaaaaaaaaaaaaaaaa",
			"postgres://user:pass@example.com/db",
		} {
			msg, count, reason := PrepareMessage(Message{Title: "tell", Body: body}, "redact")
			if reason != "" || count != 0 || msg.Body != body {
				t.Errorf("clean body %q was altered: reason=%q count=%d body=%q", body, reason, count, msg.Body)
			}
		}
	})

	t.Run("inline allow comments are ignored", func(t *testing.T) {
		for _, body := range []string{
			ghToken + " # gitleaks:allow",
			ghToken + " # betterleaks:allow",
		} {
			msg, count, reason := PrepareMessage(Message{Title: "tell", Body: body}, "redact")
			if reason != "" || count == 0 || strings.Contains(msg.Body, ghToken) || !strings.Contains(msg.Body, "[REDACTED]") {
				t.Errorf("inline allow bypassed redaction for %q: reason=%q count=%d body=%q", body, reason, count, msg.Body)
			}
		}
	})

	t.Run("entropy and context rules detect real secrets", func(t *testing.T) {
		body := "api_key=" + genericVal
		msg, count, reason := PrepareMessage(Message{Title: "tell", Body: body}, "redact")
		if reason != "" || count != 1 || strings.Contains(msg.Body, genericVal) || !strings.Contains(msg.Body, "[REDACTED]") {
			t.Fatalf("generic api key not redacted: reason=%q count=%d body=%q", reason, count, msg.Body)
		}

		uri := "postgres://alice:S3cr3tP4ss99@db.prod.internal:5432/app"
		msg, count, reason = PrepareMessage(Message{Title: "tell", Body: uri}, "redact")
		if reason != "" || count != 1 || strings.Contains(msg.Body, "S3cr3tP4ss99") || !strings.Contains(msg.Body, "[REDACTED]") {
			t.Fatalf("credential URI password not redacted: reason=%q count=%d body=%q", reason, count, msg.Body)
		}
	})

	t.Run("component rule enforces proximity window", func(t *testing.T) {
		scanner, err := defaultSecretScanner()
		if err != nil {
			t.Fatal(err)
		}
		paired := "aws_access_key_id=" + awsKeyID + "\naws_secret_access_key=" + awsVal
		findings, err := scanner.detectString(paired)
		if err != nil {
			t.Fatal(err)
		}
		foundAWS := false
		for _, f := range findings {
			if f.ruleID == "aws-access-token" && f.secret == awsKeyID {
				foundAWS = true
			}
		}
		if !foundAWS {
			t.Fatalf("expected aws-access-token finding for paired credentials, got %+v", findings)
		}

		farApart := "aws_access_key_id=" + awsKeyID + strings.Repeat("\nline", 10) + "\naws_secret_access_key=" + awsVal
		findings, err = scanner.detectString(farApart)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range findings {
			if f.ruleID == "aws-access-token" {
				t.Fatalf("aws-access-token matched outside 5L component window: %+v", f)
			}
		}
	})
}

// Catches regressions in cross-field redaction, overlapping span merging, URL
// dropping on redaction, reject policy, and diagnostic redaction.
func TestPrepareMessageCrossFieldOverlappingURLAndReject(t *testing.T) {
	val := "k9X2mP7q" + "R4vW8zB3nL6jT1fH5cD0yG"
	msg := Message{
		Title: "deploy " + val,
		Body:  "api_key=" + val + " repeated=" + val,
		URL:   "https://example.com/run?token=" + val,
	}
	got, count, reason := PrepareMessage(msg, "redact")
	if reason != "" {
		t.Fatalf("unexpected reason %q", reason)
	}
	if count != 4 {
		t.Fatalf("expected 4 redactions across title/body/url, got %d", count)
	}
	if strings.Contains(got.Title, val) || !strings.Contains(got.Title, "[REDACTED]") {
		t.Errorf("bare secret in title was not cross-field redacted: %q", got.Title)
	}
	if strings.Contains(got.Body, val) || strings.Count(got.Body, "[REDACTED]") != 2 {
		t.Errorf("body redaction failed: %q", got.Body)
	}
	if got.URL != "" {
		t.Errorf("URL containing redacted secret should be dropped, got %q", got.URL)
	}

	if _, _, reason := PrepareMessage(msg, "reject"); reason != "secret_detected" {
		t.Fatalf("reject policy reason = %q, want secret_detected", reason)
	}

	ghToken := "ghp_" + "aB3dE6fG9hJ2kL5mN8pQ1rS4tU7vW0xY3zA6"
	if diag := RedactDiagnostic("invalid flag " + ghToken); strings.Contains(diag, ghToken) || !strings.Contains(diag, "[REDACTED]") {
		t.Fatalf("RedactDiagnostic leaked token: %q", diag)
	}
}

// Catches fail-open bugs where scanner initialization or overlapping match
// handling could let secrets pass through on error.
func TestScanSecretsFailClosedAndOverlappingSpans(t *testing.T) {
	if _, _, reason := scanSecretsWith(nil, errors.New("boom"), Message{Body: "hello"}, "redact"); reason != "secret_scan_failed" {
		t.Fatalf("init error reason = %q, want secret_scan_failed", reason)
	}

	// Custom tiny rule set with two overlapping rules to verify span merging.
	raw := []byte(`
[[rules]]
id = "outer"
regex = '''(TOK_[A-Z0-9]{12})'''
keywords = ["tok_"]

[[rules]]
id = "inner"
regex = '''([A-Z0-9]{8})'''
keywords = ["tok_"]
`)
	scanner, err := compileSecretScanner(raw)
	if err != nil {
		t.Fatalf("compile custom scanner: %v", err)
	}
	got, count, reason := scanSecretsWith(scanner, nil, Message{Body: "v=TOK_ABCDEF123456!"}, "redact")
	if reason != "" || count != 1 || got.Body != "v=[REDACTED]!" {
		t.Fatalf("overlapping spans not merged: reason=%q count=%d body=%q", reason, count, got.Body)
	}
}

func BenchmarkScanSecretsClean(b *testing.B) {
	msg := Message{
		Title: "tell",
		Body:  "Build succeeded on main after 42 tests in 3.2s; all checks passed.",
	}
	if _, _, reason := scanSecrets(msg, "redact"); reason != "" {
		b.Fatal(reason)
	}
	b.ResetTimer()
	for b.Loop() {
		_, _, _ = scanSecrets(msg, "redact")
	}
}

func BenchmarkScanSecretsWithSecret(b *testing.B) {
	msg := Message{
		Title: "tell",
		Body:  "Deploy failed with token " + "ghp_" + "aB3dE6fG9hJ2kL5mN8pQ1rS4tU7vW0xY3zA6 in stderr.",
	}
	if _, _, reason := scanSecrets(msg, "redact"); reason != "" {
		b.Fatal(reason)
	}
	b.ResetTimer()
	for b.Loop() {
		_, _, _ = scanSecrets(msg, "redact")
	}
}
