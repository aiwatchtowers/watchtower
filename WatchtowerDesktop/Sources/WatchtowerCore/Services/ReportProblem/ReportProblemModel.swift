import Foundation
import Observation

/// The Report a Problem sheet's state (#1527). The sheet renders it and owns
/// no logic: the diagnostics run (`watchtower diagnostics --json`, 10 s),
/// the Open / Save rules, the GitHub link and the clipboard rule live here.
///
/// The app writes nothing on its own: the pasteboard only on Copy Report /
/// Copy Link, a file only on Save, the browser only on Open GitHub Issue.
@MainActor @Observable
package final class ReportProblemModel: Identifiable {
    package enum Phase: Equatable {
        case collecting
        case ready(DiagnosticsAnswer)
        case failed(ReportProblemCopy.FailureReason)
    }

    package enum CopiedKind: Equatable {
        case report
        case link
    }

    package enum Notice: Equatable {
        case none
        case opened
        case tooLong
        case browserFailed
        case saveFailed(String)
        case copied(CopiedKind)
    }

    /// The Desktop's budget for the command (its own hard stop is 8 s).
    static let timeout: TimeInterval = 10

    package private(set) var phase: Phase = .collecting
    package private(set) var notice: Notice = .none
    /// True once Open GitHub Issue was pressed: Cancel shows as Done.
    package private(set) var afterOpen = false
    /// The last Open, or a later Copy Link, built a shortened link: the sheet
    /// offers Copy Report.
    package private(set) var offersCopyReport = false
    /// The last Open could not reach the browser: the sheet offers Copy Link.
    package private(set) var offersCopyLink = false

    /// "What happened?", capped at `ReportProblemLink.maxTextLength` characters.
    package var text: String {
        get { typed }
        set { typed = String(newValue.prefix(ReportProblemLink.maxTextLength)) }
    }

    private var typed = ""
    /// What the last Open said; a save failure's notice gives way back to it.
    private var openNotice: Notice = .none

    /// The main window the sheet is presented on (with File → New Window
    /// there can be several): the one `AppState.reportProblem()` fronted, or
    /// the window it opened, which claims the sheet when it appears. Nil
    /// until then. Only that window's host presents the sheet.
    package var presentingWindow: ObjectIdentifier?

    /// The running diagnostics collection, nil when none runs.
    @ObservationIgnored package private(set) var collection: Task<Void, Never>?

    /// Evaluated on every collection (the first and each Retry), inside the
    /// collection's task and off the main actor (a cold CLI lookup checks
    /// files), so a CLI installed after a "missing" failure is found by Retry.
    @ObservationIgnored private let runner: @Sendable () -> any CLIRunnerProtocol
    @ObservationIgnored private let appVersion: String
    @ObservationIgnored private let macOS: String
    /// `--iphone on|off`, read on every collection: a Retry after the hub
    /// reported its status sends the current answer.
    @ObservationIgnored private let iPhoneOn: () -> Bool
    @ObservationIgnored private let openURL: (URL) -> Bool
    /// True when the pasteboard took the text.
    @ObservationIgnored private let writePasteboard: (String) -> Bool
    @ObservationIgnored private let writeFile: (String, URL) throws -> Void

    package init(
        runner: @autoclosure @escaping @Sendable () -> any CLIRunnerProtocol,
        appVersion: String,
        macOS: String,
        iPhoneOn: @autoclosure @escaping () -> Bool,
        openURL: @escaping (URL) -> Bool,
        writePasteboard: @escaping (String) -> Bool,
        writeFile: @escaping (String, URL) throws -> Void = ReportProblemModel.writeAtomically
    ) {
        self.runner = runner
        self.appVersion = appVersion
        self.macOS = macOS
        self.iPhoneOn = iPhoneOn
        self.openURL = openURL
        self.writePasteboard = writePasteboard
        self.writeFile = writeFile
    }

    /// Writes the whole file or nothing: the old file stays as it was when
    /// the write fails.
    package nonisolated static func writeAtomically(_ text: String, to url: URL) throws {
        try Data(text.utf8).write(to: url, options: .atomic)
    }

    // MARK: - Derived state

    private var isCollecting: Bool { phase == .collecting }

    private var answer: DiagnosticsAnswer? {
        if case .ready(let answer) = phase { return answer }
        return nil
    }

    /// Open GitHub Issue: never while collecting, and only with a non-blank
    /// "What happened?".
    package var canOpen: Bool {
        !isCollecting && !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }

    /// Save Diagnostics…: in every state but collecting.
    package var canSave: Bool { !isCollecting }

    /// Copy Report: whenever the diagnostics are in (the button shows only
    /// after an Open offered it).
    package var canCopyReport: Bool { !isCollecting }

    /// Copy Link: the link needs what Open needs, so clearing the text after
    /// a failed Open disables it.
    package var canCopyLink: Bool { canOpen }

    /// "Describe the problem to continue." under the field: the diagnostics
    /// are in but Open waits for text.
    package var showsFieldRequired: Bool {
        !isCollecting && text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }

    /// Save Diagnostics…'s suggested name, `watchtower-diagnostics-<yyyy-MM-dd>.txt`
    /// on the owner's calendar day.
    package nonisolated static func saveFileName(on date: Date, timeZone: TimeZone = .current) -> String {
        let formatter = DateFormatter()
        formatter.locale = Locale(identifier: "en_US_POSIX")
        formatter.calendar = Calendar(identifier: .gregorian)
        formatter.timeZone = timeZone
        formatter.dateFormat = "yyyy-MM-dd"
        return "watchtower-diagnostics-\(formatter.string(from: date)).txt"
    }

    /// The diagnostics block exactly as it will be sent.
    package var diagnosticsText: String {
        switch phase {
        case .collecting: ""
        case .ready(let answer): answer.text
        case .failed: ReportProblemCopy.partialLines(appVersion: appVersion, macOS: macOS)
        }
    }

    /// What Copy Report and Save write: the user's text, if any, then the
    /// diagnostics block. Nothing else.
    package var report: String {
        let diagnostics = diagnosticsText
        guard !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return diagnostics }
        return text + "\n\n" + diagnostics
    }

    package var noticeText: String? {
        switch notice {
        case .none: nil
        case .opened: ReportProblemCopy.opened
        case .tooLong: ReportProblemCopy.tooLong
        case .browserFailed: ReportProblemCopy.browserFailed
        case .saveFailed(let reason): ReportProblemCopy.saveFailed(reason)
        case .copied(.report): ReportProblemCopy.reportCopied
        case .copied(.link): ReportProblemCopy.linkCopied
        }
    }

    // MARK: - Actions

    /// Starts the diagnostics run. Does nothing while one runs or once an
    /// answer is in, so a re-open of the sheet never starts a second process.
    package func start() {
        guard collection == nil, answer == nil else { return }
        collect()
    }

    /// Retry after a failed collection; a second press while the retry runs
    /// does nothing.
    package func retry() {
        guard collection == nil, case .failed = phase else { return }
        collect()
    }

    /// Open GitHub Issue: builds the link from the current text and opens it.
    /// The sheet stays open with the text.
    package func openIssue() {
        guard canOpen else { return }
        let link = makeLink()
        afterOpen = true
        let reached = openURL(link.url)
        offersCopyLink = !reached
        offersCopyReport = link.shortened
        openNotice = reached ? (link.shortened ? .tooLong : .opened) : .browserFailed
        notice = openNotice
    }

    package func copyReport() {
        guard canCopyReport else { return }
        copied(.report, wrote: writePasteboard(report))
    }

    package func copyLink() {
        guard canCopyLink else { return }
        // Built from the text as edited since Open: when this link carries the
        // paste placeholder, Copy Report must be offered with it (#2501).
        let link = makeLink()
        let wrote = writePasteboard(link.url.absoluteString)
        if wrote { offersCopyReport = link.shortened }
        copied(.link, wrote: wrote)
    }

    /// A successful save only takes back its own failure notice, returning to
    /// what the last Open said (the Copy buttons it offered stay).
    package func save(to url: URL) {
        guard canSave else { return }
        do {
            try writeFile(report, url)
            if case .saveFailed = notice { notice = openNotice }
        } catch {
            notice = .saveFailed(error.localizedDescription)
        }
    }

    /// Cancel / Done: stops a running collection (the runner terminates the
    /// child); nothing is written.
    package func cancel() {
        collection?.cancel()
        collection = nil
    }

    // MARK: - Private

    /// "Copied" only when the pasteboard took the text; a failed write drops
    /// an earlier "copied" back to what the last Open said and leaves any
    /// other notice (a save failure) as it is.
    private func copied(_ kind: CopiedKind, wrote: Bool) {
        if wrote {
            notice = .copied(kind)
        } else if case .copied = notice {
            notice = openNotice
        }
    }

    private var arguments: [String] {
        ["diagnostics", "--json", "--app-version", appVersion, "--iphone", iPhoneOn() ? "on" : "off"]
    }

    private func makeLink() -> (url: URL, shortened: Bool) {
        ReportProblemLink.make(userText: text, answer: answer, appVersion: appVersion, macOS: macOS)
    }

    private func collect() {
        phase = .collecting
        let resolve = runner
        let args = arguments
        collection = Task { [weak self] in
            let runner = await Self.resolve(resolve)
            // Closed during the lookup: never launch the CLI.
            guard !Task.isCancelled else { return }
            let result = await Self.run(runner, args: args)
            // A cancelled run (the sheet closed) changes nothing, even when
            // the runner still answers.
            guard !Task.isCancelled, let self else { return }
            self.phase = result
            self.collection = nil
        }
    }

    /// Runs the lookup on the cooperative pool, not the main actor.
    nonisolated private static func resolve(_ make: @Sendable () -> any CLIRunnerProtocol) async -> any CLIRunnerProtocol {
        make()
    }

    private static func run(_ runner: any CLIRunnerProtocol, args: [String]) async -> Phase {
        let stdout: Data
        do {
            stdout = try await runner.run(args: args, timeout: timeout)
        } catch is CancellationError {
            // The runner gave up without our cancel: there is no answer to read.
            return .failed(.unreadable)
        } catch let CLIRunnerError.nonZeroExit(code, _) {
            // `ProcessCLIRunner` reports its own timeout as exit -1.
            return .failed(code == -1 ? .timedOut : .exit(code))
        } catch {
            // `binaryNotFound`, or the binary could not be launched.
            return .failed(.missing)
        }
        guard let answer = try? DiagnosticsAnswer.decode(stdout: stdout) else {
            return .failed(.unreadable)
        }
        return .ready(answer)
    }
}
