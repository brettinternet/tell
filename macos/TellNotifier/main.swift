// Tell.app posts one desktop notification attributed to Tell and exits. When
// the notification is clicked, macOS relaunches the app, which replays the
// click actions Tell stored in userInfo and exits. Tell.app also registers
// tell://, http://, and https:// URL schemes and delegates opened URLs to
// `tell open -- <url>`. Tell computes every action; this helper only executes
// argv lists.
//
// Usage:
//   Tell post    JSON payload on stdin: {"title", "body", "thread", "sound", "actions"}
//   Tell status  prints authorized, denied, not_determined, or provisional
//   Tell         launched by macOS for a click or URL open; otherwise requests permission
//
// Exit codes: 0 success, 3 notification permission denied, 1 other failure.
import AppKit
import UserNotifications

struct Action: Codable {
    let argv: [String]
    let env: [String]?
    let dir: String?
}

struct Payload: Decodable {
    let title: String
    let body: String
    let thread: String?
    let sound: Bool?
    let actions: [Action]?
}

final class Helper: NSObject, NSApplicationDelegate, UNUserNotificationCenterDelegate {
    lazy var center = UNUserNotificationCenter.current()
    let mode = CommandLine.arguments.dropFirst().first ?? ""
    private let stateLock = NSLock()
    private var clickReceived = false
    private var urlReceived = false
    private var didFinishLaunching = false
    private var urlExitCode: Int32 = 0
    private var authFallback: DispatchWorkItem?

    func application(_ application: NSApplication, open urls: [URL]) {
        markURLReceived()
        let ok = handleOpenURLs(urls)
        let code: Int32 = ok ? 0 : 1
        stateLock.lock()
        urlExitCode = code
        let launched = didFinishLaunching
        stateLock.unlock()
        if launched && mode == "" {
            exit(code)
        }
    }

    func applicationDidFinishLaunching(_ notification: Notification) {
        center.delegate = self
        stateLock.lock()
        didFinishLaunching = true
        let handledURL = urlReceived
        let code = urlExitCode
        stateLock.unlock()

        switch mode {
        case "post": post()
        case "status": status()
        case "set-default": defaultBrowser(apply: true)
        case "default-status": defaultBrowser(apply: false)
        case "":
            if handledURL {
                exit(code)
            }
            // A click response arrives through the delegate shortly after a
            // relaunch. Without one, this was an ordinary launch: request
            // permission so the first notification is not lost to the prompt.
            scheduleAuthFallback {
                self.center.requestAuthorization(options: [.alert, .sound]) { _, _ in
                    guard !self.isHandled() else { return }
                    exit(0)
                }
            }
        default: exit(1)
        }
    }

    func scheduleAuthFallback(after delay: TimeInterval = 2, onFallback: @escaping () -> Void) {
        let fallback = DispatchWorkItem { [weak self] in
            guard let self, !self.isHandled() else { return }
            onFallback()
        }
        stateLock.lock()
        let alreadyHandled = clickReceived || urlReceived
        if !alreadyHandled { authFallback = fallback }
        stateLock.unlock()
        if !alreadyHandled {
            DispatchQueue.main.asyncAfter(deadline: .now() + delay, execute: fallback)
        }
    }

    func markClickReceived() {
        stateLock.lock()
        clickReceived = true
        let fallback = authFallback
        authFallback = nil
        stateLock.unlock()
        fallback?.cancel()
    }

    func markURLReceived() {
        stateLock.lock()
        urlReceived = true
        let fallback = authFallback
        authFallback = nil
        stateLock.unlock()
        fallback?.cancel()
    }

    private func isHandled() -> Bool {
        stateLock.lock()
        defer { stateLock.unlock() }
        return clickReceived || urlReceived
    }

    func resolveTellBinary(explicit: String? = nil) -> String? {
        let fm = FileManager.default
        if let explicit, !explicit.isEmpty, fm.isExecutableFile(atPath: explicit) {
            return explicit
        }
        if let envBin = ProcessInfo.processInfo.environment["TELL_BIN"],
           envBin.hasPrefix("/"), fm.isExecutableFile(atPath: envBin) {
            return envBin
        }
        var candidates: [String] = []
        let bundleParent = Bundle.main.bundleURL.deletingLastPathComponent()
        candidates.append(bundleParent.appendingPathComponent("bin/tell").path)
        let home = NSHomeDirectory()
        if !home.isEmpty {
            candidates.append(home + "/.local/bin/tell")
            candidates.append(home + "/.local/share/mise/shims/tell")
        }
        candidates.append("/opt/homebrew/bin/tell")
        candidates.append("/usr/local/bin/tell")
        for path in candidates {
            if fm.isExecutableFile(atPath: path) {
                return path
            }
        }
        return nil
    }

    @discardableResult
    func handleOpenURLs(_ urls: [URL], tellPath: String? = nil) -> Bool {
        guard let tellBin = resolveTellBinary(explicit: tellPath) else { return false }
        var allOK = true
        for url in urls {
            let status = runWithStatus(Action(argv: [tellBin, "open", "--", url.absoluteString], env: nil, dir: nil))
            if status != 0 { allOK = false }
        }
        return allOK
    }

    func post() {
        guard let payload = try? JSONDecoder().decode(Payload.self, from: FileHandle.standardInput.readDataToEndOfFile()) else {
            exit(1)
        }
        center.requestAuthorization(options: [.alert, .sound]) { granted, _ in
            guard granted else { exit(3) }
            let content = UNMutableNotificationContent()
            content.title = payload.title
            content.body = payload.body
            if let thread = payload.thread { content.threadIdentifier = thread }
            if payload.sound == true { content.sound = .default }
            if let actions = payload.actions, !actions.isEmpty,
               let encoded = try? JSONEncoder().encode(actions) {
                content.userInfo = ["actions": String(decoding: encoded, as: UTF8.self)]
            }
            let request = UNNotificationRequest(identifier: UUID().uuidString, content: content, trigger: nil)
            self.center.add(request) { error in exit(error == nil ? 0 : 1) }
        }
    }

    func status() {
        center.getNotificationSettings { settings in
            let names: [UNAuthorizationStatus: String] = [
                .authorized: "authorized", .denied: "denied", .notDetermined: "not_determined",
                .provisional: "provisional",
            ]
            print(names[settings.authorizationStatus] ?? "unknown")
            exit(0)
        }
    }

    func defaultBrowser(apply: Bool) {
        let appURL = Bundle.main.bundleURL.standardizedFileURL
        Task { @MainActor in
            let workspace = NSWorkspace.shared
            var ok = true
            for scheme in ["http", "https", "tell"] {
                guard let probe = URL(string: "\(scheme)://example.invalid/") else { continue }
                if apply, workspace.urlForApplication(toOpen: probe)?.standardizedFileURL != appURL {
                    do {
                        try await workspace.setDefaultApplication(at: appURL, toOpenURLsWithScheme: scheme)
                    } catch {
                        FileHandle.standardError.write(Data(("\(scheme): \(error.localizedDescription)\n").utf8))
                        ok = false
                    }
                }
                let actual = workspace.urlForApplication(toOpen: probe)?.standardizedFileURL
                print("\(scheme): \(actual?.path ?? "no handler")")
                if actual != appURL { ok = false }
            }
            exit(ok ? 0 : 1)
        }
    }

    func userNotificationCenter(_ center: UNUserNotificationCenter, didReceive response: UNNotificationResponse,
                                withCompletionHandler completionHandler: @escaping () -> Void) {
        markClickReceived()
        if response.actionIdentifier == UNNotificationDefaultActionIdentifier,
           let text = response.notification.request.content.userInfo["actions"] as? String,
           let actions = try? JSONDecoder().decode([Action].self, from: Data(text.utf8)) {
            for action in actions { run(action) }
        }
        completionHandler()
        exit(0)
    }

    // Actions run in order; a failing action does not stop later ones.
    func run(_ action: Action) {
        _ = runWithStatus(action)
    }

    func runWithStatus(_ action: Action) -> Int32 {
        guard let executable = action.argv.first else { return 1 }
        let process = Process()
        process.executableURL = URL(fileURLWithPath: executable)
        process.arguments = Array(action.argv.dropFirst())
        var environment = ProcessInfo.processInfo.environment
        for entry in action.env ?? [] {
            let parts = entry.split(separator: "=", maxSplits: 1, omittingEmptySubsequences: false).map(String.init)
            if parts.count == 2, !parts[0].isEmpty { environment[parts[0]] = parts[1] }
        }
        process.environment = environment
        if let dir = action.dir { process.currentDirectoryURL = URL(fileURLWithPath: dir) }
        process.standardInput = FileHandle.nullDevice
        process.standardOutput = FileHandle.nullDevice
        process.standardError = FileHandle.nullDevice
        guard (try? process.run()) != nil else { return 1 }
        // Bound each action so a hung command cannot keep the helper alive.
        let deadline = Date().addingTimeInterval(10)
        while process.isRunning && Date() < deadline { usleep(50_000) }
        if process.isRunning {
            process.terminate()
            return 124
        }
        return process.terminationStatus
    }
}

#if !TELL_TESTING
private let _run: Void = {
    let app = NSApplication.shared
    let helper = Helper()
    app.delegate = helper
    app.setActivationPolicy(.prohibited)
    app.run()
}()
#endif
