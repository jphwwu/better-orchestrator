// Better Orchestrator.app: the sender of the notifications the shared service
// shows itself. The service builds and signs this file on first need
// (internal/local/notifier_app.go) and starts the executable once per
// notification.
//
// Usage:
//   better-orchestrator-notifier --title T --body B [--activate BUNDLE_ID | --open-tui FILE.command] [--timeout SECONDS]
//       Posts one notification, prints "posted" when the system has it, and
//       stays alive until the user clicks it or the timeout (default 300 s)
//       ends. A click brings the app with that bundle ID to the front, or opens
//       FILE.command in Terminal.app. The click target also travels in the
//       notification itself, so a click after this process ended starts the app
//       again, and the new process routes the click.
//   better-orchestrator-notifier --status
//       Prints the notification permission without asking for it.
//   better-orchestrator-notifier
//       The system started the app for a click: wait briefly for it and exit.
//
// Exit codes: 0 done, 2 bad arguments, 3 notifications not allowed, 4 failure.

import AppKit
import UserNotifications

let exitUsage: Int32 = 2
let exitNotAllowed: Int32 = 3
let exitFailed: Int32 = 4

// How long a process started without arguments waits for the click that
// started it. The system delivers the click shortly after launch.
let launchedForClickWait: TimeInterval = 10
let defaultTimeout: TimeInterval = 300

let activateKey = "activate"
let openTUIKey = "openTUI"

enum Mode {
    case post(title: String, body: String, userInfo: [String: String], timeout: TimeInterval)
    case status
    case clickOnly
}

func fail(_ message: String, _ code: Int32) -> Never {
    FileHandle.standardError.write(Data((message + "\n").utf8))
    exit(code)
}

func parseArguments(_ arguments: [String]) -> Mode {
    if arguments.isEmpty { return .clickOnly }
    // The system may pass its own flags (-psn_, -NSDocumentRevisionsDebugMode)
    // when it starts the app; ignore everything that is not ours.
    if arguments.contains("--status") { return .status }

    var title: String?
    var body: String?
    var userInfo: [String: String] = [:]
    var timeout = defaultTimeout

    var index = 0
    func value(_ flag: String) -> String {
        index += 1
        guard index < arguments.count else { fail("missing value for \(flag)", exitUsage) }
        return arguments[index]
    }

    while index < arguments.count {
        switch arguments[index] {
        case "--title": title = value("--title")
        case "--body": body = value("--body")
        case "--activate": userInfo[activateKey] = value("--activate")
        case "--open-tui": userInfo[openTUIKey] = value("--open-tui")
        case "--timeout":
            guard let seconds = TimeInterval(value("--timeout")), seconds > 0 else {
                fail("--timeout needs a number of seconds", exitUsage)
            }
            timeout = seconds
        default: break
        }
        index += 1
    }

    if userInfo[activateKey] != nil && userInfo[openTUIKey] != nil {
        fail("use only one of --activate and --open-tui", exitUsage)
    }
    guard let title = title, let body = body else {
        // Started by the system without our flags: treat it as a click launch.
        return .clickOnly
    }
    return .post(title: title, body: body, userInfo: userInfo, timeout: timeout)
}

/// Brings the app with this bundle ID to the front when it is running.
func activate(bundleIdentifier: String, done: @escaping () -> Void) {
    let running = NSRunningApplication.runningApplications(withBundleIdentifier: bundleIdentifier)
    guard !running.isEmpty,
          let url = NSWorkspace.shared.urlForApplication(withBundleIdentifier: bundleIdentifier) else {
        done()
        return
    }
    // Going through Launch Services brings the app forward even though this
    // one is a background app without the right to activate others itself.
    let configuration = NSWorkspace.OpenConfiguration()
    configuration.activates = true
    NSWorkspace.shared.openApplication(at: url, configuration: configuration) { _, _ in done() }
}

/// Opens a .command file in Terminal.app, which runs it in a new window. That
/// needs no permission to control Terminal.
func openInTerminal(file: String, done: @escaping () -> Void) {
    let url = URL(fileURLWithPath: file)
    guard url.pathExtension == "command",
          FileManager.default.isExecutableFile(atPath: file),
          let terminal = NSWorkspace.shared.urlForApplication(withBundleIdentifier: "com.apple.Terminal") else {
        done()
        return
    }
    let configuration = NSWorkspace.OpenConfiguration()
    configuration.activates = true
    NSWorkspace.shared.open([url], withApplicationAt: terminal, configuration: configuration) { _, _ in done() }
}

final class Notifier: NSObject, NSApplicationDelegate, UNUserNotificationCenterDelegate {
    let mode: Mode
    let center = UNUserNotificationCenter.current()

    init(mode: Mode) {
        self.mode = mode
        super.init()
    }

    func applicationDidFinishLaunching(_ notification: Notification) {
        switch mode {
        case .status: printStatus()
        case .post(let title, let body, let userInfo, let timeout): post(title: title, body: body, userInfo: userInfo, timeout: timeout)
        case .clickOnly:
            DispatchQueue.main.asyncAfter(deadline: .now() + launchedForClickWait) { exit(0) }
        }
    }

    func printStatus() {
        center.getNotificationSettings { settings in
            print("authorization=\(describe(settings.authorizationStatus)) alert=\(describe(settings.alertSetting))")
            exit(0)
        }
    }

    func post(title: String, body: String, userInfo: [String: String], timeout: TimeInterval) {
        center.getNotificationSettings { settings in
            switch settings.authorizationStatus {
            case .denied:
                fail("notifications are turned off for Better Orchestrator in System Settings", exitNotAllowed)
            case .notDetermined:
                // Alerts only: the service plays the sounds itself.
                self.center.requestAuthorization(options: [.alert]) { granted, error in
                    if let error = error { fail("authorization failed: \(error.localizedDescription)", exitFailed) }
                    guard granted else { fail("notification permission was not granted", exitNotAllowed) }
                    self.deliver(title: title, body: body, userInfo: userInfo, timeout: timeout)
                }
            default:
                if settings.alertSetting == .disabled {
                    fail("alerts are turned off for Better Orchestrator in System Settings", exitNotAllowed)
                }
                self.deliver(title: title, body: body, userInfo: userInfo, timeout: timeout)
            }
        }
    }

    func deliver(title: String, body: String, userInfo: [String: String], timeout: TimeInterval) {
        let content = UNMutableNotificationContent()
        content.title = title
        content.body = body
        content.userInfo = userInfo
        // No sound: the service plays its own, and the F9 setting governs it.

        let request = UNNotificationRequest(identifier: UUID().uuidString, content: content, trigger: nil)
        center.add(request) { error in
            if let error = error { fail("could not post the notification: \(error.localizedDescription)", exitFailed) }
            print("posted")
            fflush(stdout)
            DispatchQueue.main.asyncAfter(deadline: .now() + timeout) { exit(0) }
        }
    }

    // A notification arrives while this process runs: show it as a banner
    // even though the app counts as active.
    func userNotificationCenter(_ center: UNUserNotificationCenter, willPresent notification: UNNotification,
                                withCompletionHandler completionHandler: @escaping (UNNotificationPresentationOptions) -> Void) {
        completionHandler([.banner, .list])
    }

    // The click. The target comes from the notification, so any process of
    // this app can route any click.
    func userNotificationCenter(_ center: UNUserNotificationCenter, didReceive response: UNNotificationResponse,
                                withCompletionHandler completionHandler: @escaping () -> Void) {
        let finish = {
            completionHandler()
            exit(0)
        }
        guard response.actionIdentifier == UNNotificationDefaultActionIdentifier else { return finish() }

        let userInfo = response.notification.request.content.userInfo
        if let bundleIdentifier = userInfo[activateKey] as? String, !bundleIdentifier.isEmpty {
            activate(bundleIdentifier: bundleIdentifier, done: finish)
        } else if let file = userInfo[openTUIKey] as? String, !file.isEmpty {
            openInTerminal(file: file, done: finish)
        } else {
            finish()
        }
    }
}

func describe(_ status: UNAuthorizationStatus) -> String {
    switch status {
    case .notDetermined: return "notDetermined"
    case .denied: return "denied"
    case .authorized: return "authorized"
    case .provisional: return "provisional"
    case .ephemeral: return "ephemeral"
    @unknown default: return "unknown"
    }
}

func describe(_ setting: UNNotificationSetting) -> String {
    switch setting {
    case .notSupported: return "notSupported"
    case .disabled: return "disabled"
    case .enabled: return "enabled"
    @unknown default: return "unknown"
    }
}

// The notification service refuses an app that Launch Services does not know,
// without asking the user. The system registers a new app only a moment after
// it appears, and the service starts this executable right after the build, so
// the app registers itself first. A failure shows as the refusal that follows.
_ = LSRegisterURL(Bundle.main.bundleURL as CFURL, true)

let application = NSApplication.shared
application.setActivationPolicy(.accessory)

let notifier = Notifier(mode: parseArguments(Array(CommandLine.arguments.dropFirst())))
// The delegate has to be set before the app finishes launching, or a click
// that started the app is missed.
notifier.center.delegate = notifier
application.delegate = notifier
application.run()
