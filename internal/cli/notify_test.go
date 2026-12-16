package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/brettinternet/tell/internal/cli"
	"github.com/brettinternet/tell/internal/config"
	"github.com/brettinternet/tell/internal/delivery"
)

// Real argv and stdin boundaries prevent accidental routing changes, shell
// interpretation, leaked secrets, and consumption of a Noon hook's JSON input.
func provider(t *testing.T, names ...string) string {
	t.Helper()
	dir := t.TempDir()
	record := filepath.Join(dir, "args")
	script := `#!/bin/sh
printf '%s\000' "$@" > "$FIXTURE_RECORD"
if read -r input; then
  printf 'inherited stdin' > "$FIXTURE_RECORD.stdin"
fi
printf 'raw-provider-output credential://private@example.invalid\n'
printf 'raw-provider-output credential://private@example.invalid\n' >&2
printf '%s\n' "$FIXTURE_STDOUT"
printf '%s\n' "$FIXTURE_STDERR" >&2
if [ -n "$FIXTURE_LOG" ]; then
  /bin/cat "$FIXTURE_LOG" >&2
fi
if [ "$FIXTURE_WAIT" = yes ]; then
  exec /bin/sleep 30
fi
exit "${FIXTURE_EXIT:-0}"
`
	names = append(names, "apprise")
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	t.Setenv("FIXTURE_RECORD", record)
	t.Setenv("FIXTURE_EXIT", "0")
	t.Setenv("FIXTURE_WAIT", "")
	t.Setenv("FIXTURE_STDOUT", "")
	t.Setenv("FIXTURE_STDERR", "")
	t.Setenv("FIXTURE_LOG", "")
	t.Setenv("APPRISE_URLS", "credential://private@example.invalid")
	return record
}

func stdin(t *testing.T, text string) *os.File {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "stdin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(text); err != nil {
		t.Fatal(err)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	original := os.Stdin
	os.Stdin = file
	t.Cleanup(func() { os.Stdin = original; file.Close() })
	return file
}

func assertResult(t *testing.T, code int, output, diagnostics, route, outcome, reason string) {
	t.Helper()
	var result delivery.Result
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatalf("invalid single object: %s: %v", output, err)
	}
	if result.SchemaVersion != 1 || result.Route != route || result.Outcome != outcome || result.ExitCode() != code {
		t.Fatalf("result: %d %s", code, output)
	}
	if reason != "" && (result.Failure == nil || result.Failure.Code != outcome || result.Failure.Reason != reason || result.Failure.Message == "") {
		t.Fatalf("failure: %s", output)
	}
	for _, secret := range []string{"body-sentinel", "credential://", "raw-provider-output"} {
		if strings.Contains(output+diagnostics, secret) {
			t.Fatalf("leaked %s: %s %s", secret, output, diagnostics)
		}
	}
}

func TestNotifyInputIsolation(t *testing.T) {
	environment(t)
	record := provider(t)
	in := stdin(t, "hook summary\n")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"Build", "finished"}, "Build finished"},
		{[]string{"Build  finished"}, "Build  finished"},
		{[]string{"-", "finished"}, "- finished"},
		{[]string{"Build", "-", "finished"}, "Build - finished"},
		{[]string{"--title", "-", "Build", "finished"}, "Build finished"},
		{[]string{"Build", "-", "finished", "--title", "T"}, "Build - finished"},
		{[]string{" - "}, " - "},
	} {
		code, out, errOut := run(append([]string{"notify"}, tc.args...)...)
		if code != 0 || out != "" || errOut != tc.want+"\n" {
			t.Fatalf("stderr: %d %q %q", code, out, errOut)
		}
		if pos, _ := in.Seek(0, io.SeekCurrent); pos != 0 {
			t.Fatal("literal consumed stdin")
		}
	}
	code, out, errOut := run("--json", "notify")
	assertResult(t, code, out, errOut, "stderr", "usage", "invalid_input")
	if code != 2 {
		t.Fatalf("missing message exit: %d", code)
	}
	if pos, _ := in.Seek(0, io.SeekCurrent); pos != 0 {
		t.Fatal("missing message consumed stdin")
	}
	// A flag after the sole dash must not turn the dash into literal text.
	code, out, errOut = run("--json", "notify", "-", "-t", "T")
	assertResult(t, code, out, "", "stderr", "accepted", "")
	if errOut != "hook summary\n\n" {
		t.Fatalf("stdin body: %q", errOut)
	}
	for _, args := range [][]string{
		{"--json", "notify", "--via", "apprise", ""},
		{"--json", "notify", "--via", "apprise", "-"},
		{"--json", "notify", "--via", "apprise", "  \n"},
	} {
		code, out, errOut = run(args...)
		assertResult(t, code, out, errOut, "apprise", "config", "empty_message")
	}
	if _, err := os.Stat(record); !os.IsNotExist(err) {
		t.Fatal("stderr or empty input launched provider")
	}
}

func TestAppriseArguments(t *testing.T) {
	base := environment(t)
	record := provider(t)
	in := stdin(t, "hook summary\n")
	project := filepath.Join(base, "selected-project")
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "provider.yaml"), []byte("urls: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"", "info", "success", "warning", "failure"} {
		args := []string{"--json", "-C", project, "notify", "--via", "apprise"}
		expected := []string{"--title", "selected-project", "--body", "body-sentinel ; $(no-shell)\nnext", "--notification-type", "info"}
		if kind != "" {
			args = append(args, "--type", kind, "--title", "custom title", "--apprise-config", "provider.yaml", "--apprise-tag", "a,b c", "--apprise-format", "markdown")
			expected[1], expected[5] = "custom title", kind
			expected = append(expected, "--config", filepath.Join(base, "provider.yaml"), "--tag", "a,b c", "--input-format", "markdown")
		}
		args = append(args, expected[3])
		code, out, errOut := run(args...)
		assertResult(t, code, out, errOut, "apprise", "accepted", "")
		data, err := os.ReadFile(record)
		if err != nil {
			t.Fatal(err)
		}
		actual := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
		if !reflect.DeepEqual(actual, expected) {
			t.Fatalf("argv: %#v want %#v", actual, expected)
		}
		if _, err := os.Stat(record + ".stdin"); !os.IsNotExist(err) {
			t.Fatal("provider inherited stdin")
		}
	}
	if pos, _ := in.Seek(0, io.SeekCurrent); pos != 0 {
		t.Fatal("notify consumed stdin")
	}
}

// Dispatch uncertainty must not become success or a safe-to-retry failure.
func TestNotifyOutcomes(t *testing.T) {
	environment(t)
	provider(t)
	for _, tc := range []struct {
		exit, outcome, reason string
		code                  int
	}{
		{"1", "failed", "provider_failure", 4}, {"2", "failed", "provider_failure", 4},
		{"3", "not_sent", "no_match", 3}, {"4", "failed", "partial", 4},
		{"5", "uncertain", "timeout", 5}, {"77", "failed", "provider_failure", 4},
	} {
		t.Setenv("FIXTURE_EXIT", tc.exit)
		code, out, errOut := run("--json", "notify", "--via", "apprise", "body-sentinel")
		if code != tc.code || errOut != "" {
			t.Fatalf("exit %s: %d %s", tc.exit, code, errOut)
		}
		assertResult(t, code, out, errOut, "apprise", tc.outcome, tc.reason)
		if !strings.Contains(out, "Apprise exit "+tc.exit) || !strings.Contains(out, "tell doctor --via apprise") {
			t.Fatalf("missing troubleshooting details: %s", out)
		}
		code, out, errOut = run("notify", "--via", "apprise", "body-sentinel")
		if code != tc.code || out != "" || strings.Contains(errOut, "credential://") || strings.Contains(errOut, "body-sentinel") || strings.Contains(errOut, "raw-provider-output") {
			t.Fatalf("unsafe human error: %d %s %s", code, out, errOut)
		}
	}
	t.Setenv("PATH", t.TempDir())
	code, out, errOut := run("--json", "notify", "--via", "apprise", "body-sentinel")
	assertResult(t, code, out, errOut, "apprise", "not_sent", "missing_executable")
	code, out, errOut = run("--json", "notify", "--via", "herdr", "body-sentinel")
	assertResult(t, code, out, errOut, "herdr", "not_sent", "missing_target")
	for _, args := range [][]string{
		{"--json", "notify"},
		{"--json", "notify", "--type", "body-sentinel", "body-sentinel"},
	} {
		code, out, errOut = run(args...)
		var result delivery.Result
		if code != 2 || json.Unmarshal([]byte(out), &result) != nil || result.Outcome != "usage" || strings.Contains(out+errOut, "body-sentinel") {
			t.Fatalf("usage: %d %s %s", code, out, errOut)
		}
	}
	// A delivery problem must never replace the wrapped command's own status.
	code, out, errOut = run("run", "--via", "apprise", "--", "/bin/sh", "-c", "echo output; exit 7")
	if code != 7 || out != "output\n" || strings.Count(errOut, "\n") != 1 || !strings.Contains(errOut, "apprise") {
		t.Fatalf("run delivery failure: %d %q %q", code, out, errOut)
	}
	code, out, errOut = run("--json", "notify", "--unknown=body-sentinel")
	assertResult(t, code, out, errOut, "", "usage", "invalid_invocation")
	code, out, errOut = run("--json", "--timeout", "body-sentinel", "notify", "body-sentinel")
	assertResult(t, code, out, errOut, "", "config", "invalid_config")
}

// Capture both streams without exposing provider text, even for oversized logs.
func TestAppriseDiagnostics(t *testing.T) {
	environment(t)
	provider(t)
	t.Setenv("FIXTURE_EXIT", "1")
	for _, tc := range []struct{ log, hint string }{
		{"401 Unauthorized", "authentication or permission error"},
		{"Too Many Requests", "rate limiting"},
		{"Failed to establish a new connection", "connection error"},
		{"CERTIFICATE_VERIFY_FAILED", "TLS certificate error"},
		{"Request timed out", "timeout; check provider availability"},
		{"No service(s) to notify", "no services found"},
		{"unrecognized failure", "For details, run apprise -vv"},
	} {
		for _, stream := range []string{"FIXTURE_STDOUT", "FIXTURE_STDERR"} {
			t.Setenv(stream, tc.log+" credential://private@example.invalid body-sentinel")
			for _, jsonOutput := range []bool{false, true} {
				args := []string{"notify", "--via", "apprise", "body-sentinel"}
				if jsonOutput {
					args = append([]string{"--json"}, args...)
				}
				code, out, diag := run(args...)
				if code != 4 || !strings.Contains(out+diag, tc.hint) || !strings.Contains(out+diag, "Apprise exit 1") {
					t.Fatalf("missing diagnostic: %d %s %s", code, out, diag)
				}
				for _, secret := range []string{"credential://", "body-sentinel", "raw-provider-output"} {
					if strings.Contains(out+diag, secret) {
						t.Fatalf("provider text leaked: %s", secret)
					}
				}
			}
			t.Setenv(stream, "")
		}
	}
	log := filepath.Join(t.TempDir(), "provider.log")
	if err := os.WriteFile(log, []byte(strings.Repeat("body-sentinel", 200000)), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FIXTURE_LOG", log)
	code, out, diag := run("--json", "notify", "--via", "apprise", "body-sentinel")
	assertResult(t, code, out, diag, "apprise", "failed", "provider_failure")
	if !strings.Contains(out, "diagnostic capture truncated") || len(out) > 2048 {
		t.Fatalf("unbounded or unmarked diagnostic: %d bytes", len(out))
	}
	t.Setenv("FIXTURE_EXIT", "0")
	code, out, diag = run("--json", "notify", "--via", "apprise", "body-sentinel")
	assertResult(t, code, out, diag, "apprise", "accepted", "")
}

// A descendant holding log pipes open must not turn a known exit into timeout.
func TestAppriseExitBeforeLogCleanup(t *testing.T) {
	environment(t)
	record := provider(t)
	script := "#!/bin/sh\nprintf '%s' \"$$\" > \"$FIXTURE_RECORD\"\n/bin/sleep 1 &\nexit \"$FIXTURE_EXIT\"\n"
	if err := os.WriteFile(filepath.Join(filepath.Dir(record), "apprise"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ exit, outcome, reason string }{
		{"0", "accepted", ""},
		{"3", "not_sent", "no_match"},
	} {
		t.Setenv("FIXTURE_EXIT", tc.exit)
		if err := os.WriteFile(record, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		var out, diag bytes.Buffer
		done := make(chan int, 1)
		go func() {
			done <- cli.Run(ctx, []string{"tell", "--json", "notify", "--via", "apprise", "body-sentinel"}, config.BuildOpts{}, &out, &diag)
		}()
		// Cancel only after the provider is reaped, while its descendant still
		// holds the log pipe. Avoid a short deadline racing process startup.
		ticker := time.NewTicker(time.Millisecond)
		deadline := time.After(3 * time.Second)
	waitExit:
		for {
			select {
			case <-ticker.C:
				data, _ := os.ReadFile(record)
				pid, err := strconv.Atoi(string(data))
				if err == nil && syscall.Kill(pid, 0) == syscall.ESRCH {
					break waitExit
				}
			case <-deadline:
				ticker.Stop()
				cancel()
				<-done
				t.Fatal("provider did not exit")
			}
		}
		ticker.Stop()
		cancel()
		code := <-done
		assertResult(t, code, out.String(), diag.String(), "apprise", tc.outcome, tc.reason)
	}
}

// Cancelling an idle input pipe must exit before EOF, without dispatching.
func TestNotifyInputCancellation(t *testing.T) {
	environment(t)
	record := provider(t)
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	original := os.Stdin
	os.Stdin = reader
	defer func() { os.Stdin = original; writer.Close(); reader.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out, errOut bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- cli.Run(ctx, []string{"tell", "--json", "notify", "--via", "apprise", "-"}, config.BuildOpts{}, &out, &errOut)
	}()
	// Give the command time to enter its read; stdin remains open throughout.
	time.AfterFunc(50*time.Millisecond, cancel)
	select {
	case code := <-done:
		assertResult(t, code, out.String(), errOut.String(), "apprise", "config", "cancelled")
	case <-time.After(2 * time.Second):
		writer.Close()
		<-done
		t.Fatal("cancellation waited for stdin EOF")
	}
	if _, err := os.Stat(record); !os.IsNotExist(err) {
		t.Fatal("cancelled input launched provider")
	}
}

type countingInfiniteReader struct {
	prefix []byte
	read   int64
}

func (r *countingInfiniteReader) Read(p []byte) (int, error) {
	n := 0
	if len(r.prefix) > 0 {
		n = copy(p, r.prefix)
		r.prefix = r.prefix[n:]
	}
	for i := n; i < len(p); i++ {
		p[i] = 'a'
	}
	r.read += int64(len(p))
	return len(p), nil
}

func infiniteStdin(t *testing.T, prefix string) {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	original := os.Stdin
	os.Stdin = reader
	done := make(chan struct{})
	go func() {
		defer close(done)
		chunk := bytes.Repeat([]byte("a"), 32*1024)
		if prefix != "" {
			if _, err := writer.Write([]byte(prefix)); err != nil {
				return
			}
		}
		for {
			if _, err := writer.Write(chunk); err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() {
		os.Stdin = original
		reader.Close()
		writer.Close()
		<-done
	})
}

// Unbounded stdin must stop at the 1 MiB cap without OOM, secret scanning, or dispatch.
func TestNotifyStdinLimit(t *testing.T) {
	const limit = 1 << 20
	t.Run("oversized-pipe", func(t *testing.T) {
		environment(t)
		record := provider(t)
		infiniteStdin(t, "body-sentinel\n")
		code, out, errOut := run("--json", "notify", "--via", "apprise", "-")
		assertResult(t, code, out, errOut, "apprise", "config", "input_too_large")
		if code != 1 || errOut != "" {
			t.Fatalf("oversized stdin: %d %q %q", code, out, errOut)
		}
		if _, err := os.Stat(record); !os.IsNotExist(err) {
			t.Fatal("oversized stdin launched provider")
		}
	})
	t.Run("oversized-bounded-read", func(t *testing.T) {
		environment(t)
		record := provider(t)
		var out, errOut bytes.Buffer
		root := cli.NewRootCommand(config.BuildOpts{}, &out, &errOut)
		src := &countingInfiniteReader{prefix: []byte("body-sentinel\x00")}
		root.Reader = src
		err := root.Run(context.Background(), []string{"tell", "--json", "notify", "--via", "apprise", "-"})
		result, ok := err.(*delivery.Result)
		if !ok || result.ExitCode() != 1 || result.Outcome != "config" || result.Failure == nil || result.Failure.Reason != "input_too_large" {
			t.Fatalf("unexpected result: %#v", err)
		}
		if src.read != limit+1 {
			t.Fatalf("read %d bytes, want %d", src.read, limit+1)
		}
		if strings.Contains(result.Error()+out.String()+errOut.String(), "body-sentinel") {
			t.Fatalf("leaked body: %q %q %q", result.Error(), out.String(), errOut.String())
		}
		if _, err := os.Stat(record); !os.IsNotExist(err) {
			t.Fatal("oversized stdin launched provider")
		}
	})
	t.Run("exact-limit", func(t *testing.T) {
		environment(t)
		record := provider(t)
		stdin(t, strings.Repeat("a", limit))
		code, out, errOut := run("--json", "notify", "--via", "apprise", "-")
		assertResult(t, code, out, errOut, "apprise", "accepted", "")
		if _, err := os.Stat(record); err != nil {
			t.Fatalf("exact-limit stdin did not launch provider: %v", err)
		}
	})
}

// A broken result stream must never claim nothing was sent after acceptance.
func TestNotifyResultWriteFailure(t *testing.T) {
	environment(t)
	output, err := os.Open(os.DevNull) // read-only: writing reliably fails
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	var errOut bytes.Buffer
	code := cli.Run(context.Background(), []string{"tell", "--json", "notify", "literal"}, config.BuildOpts{}, output, &errOut)
	if code != 0 || !strings.HasPrefix(errOut.String(), "literal\n") || !strings.Contains(errOut.String(), "notification accepted but result output failed") {
		t.Fatalf("post-delivery result: %d %q", code, errOut.String())
	}
}

func TestNotifyPreparation(t *testing.T) {
	environment(t)
	record := provider(t)
	for _, tc := range []struct{ input, want string }{
		{"a\x1b[31mred\x1b[0m\u202eb\u202c\u2066c\u2069\n\tend\r\b\x7f\u0085", "aredbc\n\tend"},
		{"a\x1b]0;hidden\aB\u009dhidden\u009cC\x1bPprivate\x1b\\D\x1b(B\u009b2JE", "aBCDE"},
		{"safe\x1b]unterminated", "safe"},
		{"safe\x1b\x7f]0;hidden\atail", "safetail"},
		{"safe\x1b\x7f[31mred\x1b[0m", "safered"},
		{"safe\x1b\b]0;hidden\atail", "safetail"},
		{"bad\xffutf8", "bad\ufffdutf8"},
	} {
		code, out, errOut := run("notify", tc.input)
		if code != 0 || out != "" || errOut != tc.want+"\n" {
			t.Fatalf("stderr normalization: %d %q %q", code, out, errOut)
		}
		code, out, errOut = run("--json", "notify", "--via", "apprise", "--title", tc.input, tc.input)
		assertResult(t, code, out, errOut, "apprise", "accepted", "")
		data, err := os.ReadFile(record)
		if err != nil {
			t.Fatal(err)
		}
		args := strings.Split(string(data), "\x00")
		if args[1] != tc.want || args[3] != tc.want {
			t.Fatalf("provider received unprepared input: %q", args)
		}
	}
	for _, count := range []int{1, 10000} {
		input := strings.Repeat("界", count)
		code, out, errOut := run("--json", "notify", "--via", "apprise", "--title", input, input)
		assertResult(t, code, out, errOut, "apprise", "accepted", "")
		data, err := os.ReadFile(record)
		if err != nil {
			t.Fatal(err)
		}
		args := strings.Split(string(data), "\x00")
		for _, field := range []struct {
			text  string
			limit int
		}{{args[1], 256}, {args[3], 16384}} {
			want := input
			if len(want) > field.limit {
				want = strings.Repeat("界", (field.limit-len("[truncated]"))/3) + "[truncated]"
			}
			if field.text != want || !utf8.ValidString(field.text) || len(field.text) > field.limit {
				t.Fatalf("incorrect truncation at limit %d: %d bytes", field.limit, len(field.text))
			}
		}
	}
}

func TestNotifyPreparationRejectsBeforeDispatch(t *testing.T) {
	environment(t)
	record := provider(t)
	for _, route := range []string{"stderr", "apprise"} {
		for _, tc := range []struct{ title, body, reason string }{
			{"title\x00", "body-sentinel", "invalid_message"},
			{"title", "body-sentinel\x00", "invalid_message"},
			{"title", strings.Repeat("x", 17000) + "\x00", "invalid_message"},
			{"title", "\x1b[31m\u202e", "empty_message"},
		} {
			stdin(t, tc.body)
			code, out, errOut := run("--json", "notify", "--via", route, "--title", tc.title, "-")
			assertResult(t, code, out, errOut, route, "config", tc.reason)
			if code != 1 || errOut != "" {
				t.Fatalf("invalid input dispatched: %d %q", code, errOut)
			}
		}
	}
	if _, err := os.Stat(record); !os.IsNotExist(err) {
		t.Fatal("invalid input launched provider")
	}
}

// Prevent secrets reaching argv/stderr, bypass via inline allow comments, and
// partial tokens escaping when truncation would otherwise hide their suffix.
func TestNotifySecrets(t *testing.T) {
	for _, policy := range []string{"redact", "reject"} {
		for _, field := range []string{"title", "body"} {
			t.Run(policy+"/"+field, func(t *testing.T) {
				environment(t)
				record := provider(t)
				if policy == "reject" {
					writeUserConfig(t, "secrets: {policy: reject}\n")
				}
				// Construct a synthetic GitHub token, not a usable credential.
				token := "ghp_" + "aB3dE6fG9hJ2kL5mN8pQ1rS4tU7vW0xY3zA6"
				title, body := "title", "message"
				if field == "title" {
					title = token
				} else {
					body = token
				}
				code, out, errOut := run("--json", "notify", "--via", "apprise", "--title", title, body)
				if strings.Contains(out+errOut, token) {
					t.Fatal("secret leaked in result")
				}
				if policy == "reject" {
					assertResult(t, code, out, errOut, "apprise", "config", "secret_detected")
					if code != 1 {
						t.Fatal("reject did not exit 1")
					}
					if _, err := os.Stat(record); !os.IsNotExist(err) {
						t.Fatal("reject launched provider")
					}
					return
				}
				assertResult(t, code, out, errOut, "apprise", "accepted", "")
				var result delivery.Result
				if err := json.Unmarshal([]byte(out), &result); err != nil || result.Redactions != 1 {
					t.Fatalf("redaction count: %s", out)
				}
				data, err := os.ReadFile(record)
				if err != nil || strings.Contains(string(data), token) || !strings.Contains(string(data), "[REDACTED]") {
					t.Fatal("provider did not receive redacted text")
				}
				for _, input := range []string{
					token + " " + token + " # gitleaks:allow",
					token + " # betterleaks:allow",
					"ghp_\x1b[31m" + strings.TrimPrefix(token, "ghp_"),
					strings.Repeat("x", 16370) + " " + token,
				} {
					code, _, errOut = run("--json", "notify", input)
					if code != 0 || strings.Contains(errOut, "ghp_") || !strings.Contains(errOut, "[REDACTED]") {
						t.Fatalf("unsafe stderr preparation: exit %d", code)
					}
				}
			})
		}
	}
	// A context rule matching in one field must redact the bare value in the other.
	t.Run("cross-field", func(t *testing.T) {
		environment(t)
		record := provider(t)
		value := "aZ3kP9qW7xL2mN8vB4tR6yH1"
		code, out, errOut := run("--json", "notify", "--via", "apprise", "--title", "api_key="+value, "value "+value)
		assertResult(t, code, out, errOut, "apprise", "accepted", "")
		data, err := os.ReadFile(record)
		if err != nil || strings.Contains(string(data), value) {
			t.Fatal("secret detected in title leaked through body")
		}
	})
}

// A link must never smuggle a non-web target, credentials, or terminal control
// into a route, and a link carrying a secret must never be delivered at all.
func TestNotifyURL(t *testing.T) {
	environment(t)
	record := provider(t)
	link := "https://example.com/owner/repo/actions/runs/1"
	code, out, errOut := run("--json", "notify", "--via", "apprise", "--url", link, "message")
	assertResult(t, code, out, errOut, "apprise", "accepted", "")
	data, err := os.ReadFile(record)
	if args := strings.Split(string(data), "\x00"); err != nil || args[3] != "message\n"+link || strings.Contains(out, link) {
		t.Fatalf("apprise body %q, result %s", args, out)
	}
	if code, _, errOut := run("notify", "--url", link, "message"); code != 0 || errOut != "message\n"+link+"\n" {
		t.Fatalf("stderr: %d %q", code, errOut)
	}
	if err := os.Remove(record); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{
		"/relative", "example.com/path", "file:///etc/passwd", "javascript:alert(1)", "https://user:pass@example.com/",
		"https://example.com/" + strings.Repeat("a", 500), "https://example.com/a\nb", "https://example.com/a b", "https://example.com/\x1b[31m", "https://example.com/\u202egpj.exe",
	} {
		code, out, errOut := run("--json", "notify", "--via", "apprise", "--url", invalid, "message")
		assertResult(t, code, out, errOut, "apprise", "usage", "invalid_input")
		if code != 2 {
			t.Fatalf("%q exited %d", invalid, code)
		}
	}
	if _, err := os.Stat(record); !os.IsNotExist(err) {
		t.Fatal("invalid URL launched provider")
	}

	// Construct a synthetic GitHub token, not a usable credential.
	token := "ghp_" + "aB3dE6fG9hJ2kL5mN8pQ1rS4tU7vW0xY3zA6"
	code, out, errOut = run("--json", "notify", "--via", "apprise", "--url", "https://example.com/?t="+token, "message")
	assertResult(t, code, out, errOut, "apprise", "accepted", "")
	var result delivery.Result
	data, _ = os.ReadFile(record)
	if err := json.Unmarshal([]byte(out), &result); err != nil || result.Redactions != 1 || strings.Split(string(data), "\x00")[3] != "message" {
		t.Fatalf("secret URL was not dropped: %s %q", out, data)
	}
	writeUserConfig(t, "secrets: {policy: reject}\n")
	code, out, errOut = run("--json", "notify", "--via", "apprise", "--url", "https://example.com/?t="+token, "message")
	assertResult(t, code, out, errOut, "apprise", "config", "secret_detected")
	if strings.Contains(out+errOut, token) {
		t.Fatal("secret leaked in result")
	}
}

func TestNotifyInterruption(t *testing.T) {
	for _, route := range []string{"apprise", "desktop", "command", "herdr"} {
		for _, cancelAfterStart := range []bool{false, true} {
			t.Run(map[bool]string{false: "timeout", true: "cancellation"}[cancelAfterStart], func(t *testing.T) {
				environment(t)
				record := provider(t, "osascript", "notify-send", "herdr")
				t.Setenv("TELL_HERDR_SESSION", "selected")
				writeUserConfig(t, "notify: {command: [apprise]}\n")
				t.Setenv("FIXTURE_WAIT", "yes")
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				timeout := "100ms"
				if cancelAfterStart {
					timeout = "5s"
				}
				var out, errOut bytes.Buffer
				done := make(chan int, 1)
				go func() {
					done <- cli.Run(ctx, []string{"tell", "--json", "--timeout", timeout, "notify", "--via", route, "body-sentinel"}, config.BuildOpts{}, &out, &errOut)
				}()
				if cancelAfterStart {
					deadline := time.After(3 * time.Second)
					ticker := time.NewTicker(time.Millisecond)
					defer ticker.Stop()
				waitStart:
					for {
						select {
						case <-ticker.C:
							if _, err := os.Stat(record); err == nil {
								cancel()
								break waitStart
							}
						case <-deadline:
							cancel()
							<-done
							t.Fatal("provider did not start")
						}
					}
				}
				code := <-done
				reason := "timeout"
				if cancelAfterStart {
					reason = "cancelled"
				}
				assertResult(t, code, out.String(), errOut.String(), route, "uncertain", reason)
			})
		}
	}
}

func TestDesktopNotify(t *testing.T) {
	environment(t)
	record := provider(t, "osascript", "notify-send")
	for _, exit := range []string{"0", "1", "3", "5"} {
		t.Setenv("FIXTURE_EXIT", exit)
		code, out, errOut := run("--json", "notify", "--via", "desktop", "body-sentinel")
		outcome, reason := "accepted", ""
		if exit != "0" {
			outcome, reason = "failed", "provider_failure"
		}
		assertResult(t, code, out, errOut, "desktop", outcome, reason)
	}
	if _, err := os.Stat(record); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	code, out, errOut := run("--json", "notify", "--via", "desktop", "body-sentinel")
	reason := "missing_executable"
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		reason = "unsupported_platform"
	}
	assertResult(t, code, out, errOut, "desktop", "not_sent", reason)
}

func TestNotifyAndRunInbox(t *testing.T) {
	environment(t)
	var payloads []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/events" || r.Header.Get("Authorization") != "Bearer cli-inbox-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		payloads = append(payloads, body)
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"accepted":true,"event_id":"evt_cli"}`))
	}))
	defer server.Close()

	t.Setenv("CLI_INBOX_TOKEN", "cli-inbox-secret")
	t.Setenv("HERDR_WORKSPACE_ID", "wTC")
	t.Setenv("HERDR_PANE_ID", "wTC:pP")
	t.Setenv("HERDR_AGENT_NAME", "")
	writeUserConfig(t, "notify: {via: inbox}\ninbox: {url: "+server.URL+", token_env: CLI_INBOX_TOKEN, machine: baja}\n")

	code, out, errOut := run("--json", "notify", "--level", "high", "--type", "warning", "--url", "https://example.com/ci/1", "Build warning")
	assertResult(t, code, out, errOut, "inbox", "accepted", "")
	if len(payloads) != 1 || payloads[0]["summary"] != "Build warning" || payloads[0]["urgency"] != "high" || payloads[0]["kind"] != "alert" {
		t.Fatalf("notify payload = %+v", payloads)
	}
	if details, _ := payloads[0]["details"].(string); !strings.Contains(details, "https://example.com/ci/1") {
		t.Fatalf("notify details missing url: %q", details)
	}
	if herdr, _ := payloads[0]["herdr"].(map[string]any); herdr["machine"] != "baja" || herdr["workspace_id"] != "wTC" || herdr["pane_id"] != "wTC:pP" {
		t.Fatalf("notify herdr = %+v", herdr)
	}

	code, out, errOut = run("run", "--level", "low", "--", "sh", "-c", "exit 0")
	if code != 0 || errOut != "" || len(payloads) != 2 {
		t.Fatalf("run inbox: code=%d out=%q err=%q payloads=%d", code, out, errOut, len(payloads))
	}
	if payloads[1]["kind"] != "completed" || payloads[1]["urgency"] != "low" {
		t.Fatalf("run payload = %+v", payloads[1])
	}
}
