//go:build darwin

package delivery

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestTellAppClickEnvAndFallback compiles macos/TellNotifier/main.swift and
// exercises Helper directly to guard against:
//   - empty click env values (TELL_URL=, TELL_ORIGIN_HERDR_WORKSPACE=) being
//     dropped and breaking `sh -u` on_click scripts, or '=' inside values
//     being truncated;
//   - the 2-second permission-request fallback firing and killing click
//     actions that take longer than 2 seconds when didReceive runs off the
//     main queue.
func TestTellAppClickEnvAndFallback(t *testing.T) {
	if _, err := exec.LookPath("xcrun"); err != nil {
		t.Skip("xcrun not available")
	}

	tmp := t.TempDir()
	srcPath := filepath.Join("..", "..", "macos", "TellNotifier", "main.swift")
	src, err := os.ReadFile(srcPath)
	if err != nil {
		t.Fatalf("read main.swift: %v", err)
	}
	helperSwift := filepath.Join(tmp, "helper.swift")
	if err := os.WriteFile(helperSwift, src, 0o600); err != nil {
		t.Fatalf("write helper.swift: %v", err)
	}

	outFile := filepath.Join(tmp, "env.out")
	driverSwift := filepath.Join(tmp, "main.swift")
	driver := `import Foundation

let outPath = CommandLine.arguments[1]

func fail(_ msg: String) -> Never {
    fputs("FAIL: \(msg)\n", stderr)
    exit(1)
}

// 1. Empty env values must be set (safe under sh -u) and '=' in values preserved.
do {
    let helper = Helper()
    let script = """
        set -eu
        printf 'url=<%s>\\nws=<%s>\\napp=<%s>\\nquery=<%s>\\n' \
            "$TELL_URL" "$TELL_ORIGIN_HERDR_WORKSPACE" "$TELL_ORIGIN_APP" "$TELL_QUERY" > "$1"
        """
    helper.run(Action(
        argv: ["/bin/sh", "-c", script, "_", outPath],
        env: [
            "TELL_URL=",
            "TELL_ORIGIN_HERDR_WORKSPACE=",
            "TELL_ORIGIN_APP=",
            "TELL_QUERY=https://example.com/run?a=1&b=2=3",
            "MALFORMED_NO_EQUALS",
            "=ignored_empty_key",
        ],
        dir: nil
    ))
    guard let got = try? String(contentsOfFile: outPath, encoding: .utf8) else {
        fail("env output file was not written")
    }
    let want = "url=<>\nws=<>\napp=<>\nquery=<https://example.com/run?a=1&b=2=3>\n"
    if got != want {
        fail("env mismatch:\ngot:  \(got.debugDescription)\nwant: \(want.debugDescription)")
    }
}

// 2. Click arriving off the main queue cancels the 2-second fallback so a >2s
//    action completes while the main run loop is active.
do {
    let helper = Helper()
    var fallbackFired = false
    helper.scheduleAuthFallback {
        fallbackFired = true
    }

    var actionDone = false
    let marker = outPath + ".slow"
    DispatchQueue.global(qos: .userInitiated).asyncAfter(deadline: .now() + 0.05) {
        helper.markClickReceived()
        helper.run(Action(
            argv: ["/bin/sh", "-c", "sleep 2.3 && printf ok > \"$1\"", "_", marker],
            env: nil,
            dir: nil
        ))
        DispatchQueue.main.async {
            actionDone = true
        }
    }

    let limit = Date().addingTimeInterval(6)
    while !actionDone && Date() < limit {
        RunLoop.main.run(mode: .default, before: Date().addingTimeInterval(0.05))
    }
    if !actionDone {
        fail("slow click action did not finish before deadline")
    }
    if fallbackFired {
        fail("2-second auth fallback fired after click was received")
    }
    guard let got = try? String(contentsOfFile: marker, encoding: .utf8), got == "ok" else {
        fail("slow click action did not write completion marker")
    }
}

// 3. Click arriving before scheduleAuthFallback also suppresses the fallback.
do {
    let helper = Helper()
    var fallbackFired = false
    helper.markClickReceived()
    helper.scheduleAuthFallback(after: 0.05) {
        fallbackFired = true
    }
    RunLoop.main.run(until: Date().addingTimeInterval(0.15))
    if fallbackFired {
        fail("auth fallback fired even though click arrived first")
    }
}

// 4. Without a click, the fallback still fires.
do {
    let helper = Helper()
    var fallbackFired = false
    helper.scheduleAuthFallback(after: 0.05) {
        fallbackFired = true
    }
    let limit = Date().addingTimeInterval(1)
    while !fallbackFired && Date() < limit {
        RunLoop.main.run(mode: .default, before: Date().addingTimeInterval(0.02))
    }
    if !fallbackFired {
        fail("auth fallback did not fire when no click was received")
    }
}

// 5. URL open delegates to tell open -- <url> and suppresses auth fallback.
do {
    let helper = Helper()
    var fallbackFired = false
    helper.markURLReceived()
    helper.scheduleAuthFallback(after: 0.05) {
        fallbackFired = true
    }
    let urlOut = outPath + ".url"
    let fakeTell = outPath + ".fake-tell"
    let fakeScript = "#!/bin/sh\nprintf '%s|%s|%s' \"$1\" \"$2\" \"$3\" > \"\(urlOut)\"\n"
    try! fakeScript.write(toFile: fakeTell, atomically: true, encoding: .utf8)
    try! FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: fakeTell)
    let ok = helper.handleOpenURLs([URL(string: "tell://herdr?workspace=w1A&tab=w1A:t2")!], tellPath: fakeTell)
    if !ok {
        fail("handleOpenURLs returned false")
    }
    RunLoop.main.run(until: Date().addingTimeInterval(0.15))
    if fallbackFired {
        fail("auth fallback fired after URL open")
    }
    guard let got = try? String(contentsOfFile: urlOut, encoding: .utf8),
          got == "open|--|tell://herdr?workspace=w1A&tab=w1A:t2" else {
        fail("unexpected fake tell argv output")
    }
}
`
	if err := os.WriteFile(driverSwift, []byte(driver), 0o600); err != nil {
		t.Fatalf("write driver.swift: %v", err)
	}

	bin := filepath.Join(tmp, "tell-helper-test")
	compile := exec.Command("xcrun", "swiftc", "-D", "TELL_TESTING", "-o", bin, helperSwift, driverSwift)
	if out, err := compile.CombinedOutput(); err != nil {
		t.Fatalf("swiftc failed: %v\n%s", err, out)
	}

	// Pre-populate TELL_URL so the test also proves TELL_URL= overrides an
	// inherited non-empty value with an empty string.
	run := exec.Command(bin, outFile)
	run.Env = append(os.Environ(), "TELL_URL=inherited-must-be-cleared")
	if out, err := run.CombinedOutput(); err != nil {
		t.Fatalf("helper test failed: %v\n%s", err, strings.TrimSpace(string(out)))
	}
}
