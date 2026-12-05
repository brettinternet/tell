package delivery

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/brettinternet/tell/internal/config"
)

// Explicit --via selection must not invoke checkIMessage (which launches
// Messages.app on macOS) when imessage is configured but not selected.
func TestDoctorSkipsIMessageOnExplicitViaOverride(t *testing.T) {
	dir := t.TempDir()
	called := filepath.Join(dir, "osascript.called")
	t.Setenv("PATH", dir)
	script := "#!/bin/sh\n: > " + called + "\nexit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "osascript"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Timeout:  "2s",
		Notify:   config.Notify{Via: "stderr"},
		IMessage: config.IMessage{To: "+15551234567"},
		Origins:  map[string]string{"notify.via": "flag:--via"},
	}
	results := Doctor(context.Background(), cfg)
	if len(results) != 1 || results[0].Route != "stderr" || !results[0].Ready {
		t.Fatalf("unexpected doctor results: %+v", results)
	}
	if _, err := os.Stat(called); !os.IsNotExist(err) {
		t.Fatal("checkIMessage ran osascript despite --via stderr override")
	}
}

// Default doctor checks routes configured under notify.levels in deterministic
// order without duplicating routes already covered by notify.via or earlier levels.
func TestDoctorChecksNotifyLevelsWithoutDuplicates(t *testing.T) {
	t.Setenv("PO_TOKEN", "012345678901234567890123456789")
	t.Setenv("PO_USER", "abcdefghijklmnopqrstuvwxyz1234")
	t.Setenv("PATH", t.TempDir())
	cfg := config.Config{
		Timeout:  "2s",
		Pushover: config.Pushover{TokenEnv: "PO_TOKEN", UserEnv: "PO_USER"},
		Notify: config.Notify{
			Via: "stderr",
			Levels: map[string]config.NotifyLevel{
				"low":      {Via: "stderr"},
				"high":     {Steps: []config.NotifyStep{{Via: "pushover"}, {Via: "stderr"}}},
				"critical": {Steps: []config.NotifyStep{{Via: "apprise", Tag: "phone"}, {Via: "pushover"}}},
			},
		},
		Origins: map[string]string{"notify.via": "/tmp/config.yaml"},
	}
	results := Doctor(context.Background(), cfg)
	var got []string
	for _, r := range results {
		name := r.Route
		if r.Label != "" {
			name = r.Label
		}
		got = append(got, name)
	}
	want := []string{"stderr", "pushover", "apprise:phone"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("doctor routes = %v, want %v (full: %+v)", got, want, results)
	}
	if !results[0].Ready || !results[1].Ready || results[2].Ready || results[2].Reason != "missing_executable" {
		t.Fatalf("unexpected readiness values: %+v", results)
	}
}

// Independent route probes must execute concurrently while preserving
// deterministic result order (selected steps, then configured routes).
func TestDoctorRunsProbesConcurrentlyWithDeterministicOrder(t *testing.T) {
	dir := t.TempDir()
	appriseStarted := filepath.Join(dir, "apprise.started")
	herdrStarted := filepath.Join(dir, "herdr.started")
	t.Setenv("PATH", dir)

	// Each probe creates its marker and waits for the other's marker before
	// succeeding. Sequential execution would time out instead of completing.
	apprise := `#!/bin/sh
: > "` + appriseStarted + `"
i=0
while [ ! -f "` + herdrStarted + `" ]; do
  i=$((i + 1))
  [ "$i" -ge 100 ] && exit 1
  /bin/sleep 0.02
done
printf '   1. service://ok\n'
`
	herdr := `#!/bin/sh
: > "` + herdrStarted + `"
i=0
while [ ! -f "` + appriseStarted + `" ]; do
  i=$((i + 1))
  [ "$i" -ge 100 ] && exit 1
  /bin/sleep 0.02
done
printf '{"sessions":[{"name":"work","running":true}]}'
`
	if err := os.WriteFile(filepath.Join(dir, "apprise"), []byte(apprise), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "herdr"), []byte(herdr), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Timeout: "3s",
		Notify:  config.Notify{Via: "apprise"},
		Apprise: config.Apprise{Tag: "ops"},
		Herdr:   config.Herdr{Session: "work"},
		Origins: map[string]string{"notify.via": "/tmp/config.yaml"},
	}
	results := Doctor(context.Background(), cfg)
	if len(results) != 2 {
		t.Fatalf("expected 2 results, got %+v", results)
	}
	if results[0].Route != "apprise" || !results[0].Ready || results[1].Route != "herdr" || !results[1].Ready {
		t.Fatalf("expected concurrent ready [apprise, herdr], got %+v", results)
	}
}
