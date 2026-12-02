import AppKit
import WatchtowerCore

/// Help → Report a Problem… and Settings → System → Logs (#1527): one sheet on
/// the main window over `ReportProblemModel`.
extension AppState {
    /// Fronts the main window (opening one when none is visible, so the sheet
    /// never lands behind Settings or nowhere), then presents the sheet. A
    /// second call while it is shown keeps the same model: the one presented
    /// sheet comes forward with its text, and no second collection starts.
    /// The window it fronts presents the sheet (`presentingWindow`); a second
    /// call fronts that window first. `runner` is resolved again on every
    /// collection, so Retry finds a CLI installed after a "missing" failure.
    func reportProblem(
        windows: [NSWindow]? = nil,
        activate: () -> Void = ActivationPolicyDecision.becomeRegularAndActivate,
        runner: @autoclosure @escaping @Sendable () -> any CLIRunnerProtocol = AppState.reportProblemRunner()
    ) {
        // Best first (`reportProblemWindowOrder`): a new report, or a draft
        // whose window is gone, lands on the key main window when there is one.
        let all = Self.reportProblemWindowOrder(windows ?? Self.frontToBackWindows())
        if let model = reportProblemModel {
            let presenting = all.first {
                ObjectIdentifier($0) == model.presentingWindow
                    && TrayAppDelegate.isMainWindow($0) && ($0.isVisible || $0.isMiniaturized)
            }
            if let presenting {
                bringMainWindowForward(windows: [presenting], activate: activate)
            } else {
                // Its window closed before the sheet showed (or none claimed
                // it yet): the window fronted now, or opened, takes it.
                model.presentingWindow = bringMainWindowForward(windows: all, activate: activate)
                    .map(ObjectIdentifier.init)
            }
            return
        }
        let shown = bringMainWindowForward(windows: all, activate: activate)
        let model = ReportProblemModel(
            runner: runner(),
            appVersion: Bundle.main.infoDictionary?["CFBundleShortVersionString"] as? String ?? "dev",
            macOS: Self.reportProblemMacOS(ProcessInfo.processInfo.operatingSystemVersion),
            // Read on every collection, so Retry sees a hub status that arrived late.
            iPhoneOn: Self.reportProblemIPhoneOn(
                hubState: self.hubCenter?.status?.state,
                mobileSyncMode: self.managedPolicy.policy.mobileSyncMode
            ),
            openURL: { NSWorkspace.shared.open($0) },
            writePasteboard: { text in
                NSPasteboard.general.clearContents()
                return NSPasteboard.general.setString(text, forType: .string)
            }
        )
        model.presentingWindow = shown.map(ObjectIdentifier.init)
        reportProblemModel = model
        model.start()
    }

    /// The main windows a report may land on, best first: the key one, then
    /// the visible ones in the order given (front to back), then minimized
    /// ones — so with two main windows the sheet never goes to the one
    /// behind, nor restores a minimized one while another is on screen.
    static func reportProblemWindowOrder(_ windows: [NSWindow]) -> [NSWindow] {
        let main = windows.filter(TrayAppDelegate.isMainWindow)
        return main.filter { $0.isVisible && $0.isKeyWindow }
            + main.filter { $0.isVisible && !$0.isKeyWindow }
            + main.filter { !$0.isVisible && $0.isMiniaturized }
    }

    /// The app's windows front to back (`orderedWindows`), then any it
    /// leaves out, so a minimized window is still found.
    private static func frontToBackWindows() -> [NSWindow] {
        guard let app = NSApp else { return [] }
        let ordered = app.orderedWindows
        return ordered + app.windows.filter { window in !ordered.contains { $0 === window } }
    }

    /// The sheet `window`'s host presents: the open one when `window` is its
    /// presenting window, nil in every other main window.
    func reportProblemModel(presentedIn window: ObjectIdentifier?) -> ReportProblemModel? {
        guard let model = reportProblemModel, let window, model.presentingWindow == window else { return nil }
        return model
    }

    /// A main window's host appeared, or the sheet opened while no window
    /// was visible: the first window to look claims a sheet nobody presents
    /// yet (the window `reportProblem()` just opened).
    func claimReportProblem(for window: ObjectIdentifier?) {
        guard let model = reportProblemModel, model.presentingWindow == nil, let window else { return }
        model.presentingWindow = window
    }

    /// Every way the sheet goes away (Cancel, Done, Esc, the window closing):
    /// stops a running collection — the runner terminates the child — and
    /// keeps nothing. Only the model on screen is dropped, so a late
    /// `onDisappear` of a closed sheet never takes a newer one with it.
    func closeReportProblem(_ model: ReportProblemModel) {
        model.cancel()
        if reportProblemModel === model { reportProblemModel = nil }
    }

    /// The installed CLI, or one that reports it missing (the sheet then
    /// shows "the watchtower command is missing" and the partial lines).
    nonisolated static func reportProblemRunner() -> any CLIRunnerProtocol {
        ProcessCLIRunner.makeDefault() ?? UnresolvedCLIRunner()
    }

    /// `--iphone on` only while the Go hub serves Mobile (its status is
    /// anything but `off`) and the organization's `MobileSync` allows it.
    /// No status yet reads as off: the report never claims a companion the
    /// app has not seen.
    nonisolated static func reportProblemIPhoneOn(hubState: String?, mobileSyncMode: String) -> Bool {
        guard mobileSyncMode != "off", let hubState else { return false }
        return hubState != "off"
    }

    /// `macOS <x.y>` of the partial lines and the link.
    nonisolated static func reportProblemMacOS(_ version: OperatingSystemVersion) -> String {
        "\(version.majorVersion).\(version.minorVersion)"
    }
}
