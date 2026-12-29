import Foundation
import Observation

/// One project's Watchman setup: the Watchman section of Project setup. The
/// stored rows come from the database; the default and the learning line
/// from `watchman settings get`. Every write is a CLI call, and the last
/// write wins.
///
/// One instance per workbench (`WatchmanCenter.setup(workbench:)` keeps
/// them), so a running save outlives the view, and a late answer can only
/// land in its own workbench.
@MainActor
@Observable
package final class WatchmanProjectSetupModel {
    /// The stored rows of a workbench; nil when it is gone.
    package typealias ReadRows = @Sendable (Int64) async throws -> WatchmanProjectRows?

    /// Under the limits: a failed Remove, or one that stood with a warning.
    package enum LimitNote: Equatable, Sendable {
        case error(String)
        case warning(String)
    }

    /// One row write or read each.
    nonisolated static let timeout: TimeInterval = 60

    package let workbenchID: Int64
    package private(set) var rows: WatchmanProjectRows?
    /// The last read name: it outlives the rows of a workbench that is gone.
    package private(set) var name: String?
    package private(set) var settings: WatchmanProjectSettings?
    /// The workbench was merged or deleted.
    package private(set) var isGone = false
    package private(set) var isLoading = false
    /// A failed read; what was read before stays.
    package private(set) var readError: String?
    package private(set) var settingsError: String?
    /// A merge choice or an approver save runs.
    package private(set) var isSaving = false
    package private(set) var mergeError: String?
    /// The section's last failed approver save; its row shows the stored value.
    package private(set) var reviewError: String?
    /// The Progress report row's last failed save; it shows the stored value.
    package private(set) var checkinError: String?
    /// The Sessions at once row's last failed save; it shows the stored value.
    package private(set) var sessionsError: String?
    /// Limits whose Remove runs.
    package private(set) var removing: Set<Int64> = []
    package private(set) var limitNote: LimitNote?

    @ObservationIgnored private let runner: any CLIRunnerProtocol
    @ObservationIgnored private let readRows: ReadRows
    /// Bumped by every read and every write that stood: an overtaken read
    /// publishes nothing.
    @ObservationIgnored private var loadToken = 0

    /// `rows` and `settings`: ones already read (a design shot draws them).
    package init(
        workbenchID: Int64,
        runner: any CLIRunnerProtocol,
        rows: WatchmanProjectRows? = nil,
        settings: WatchmanProjectSettings? = nil,
        readRows: @escaping ReadRows
    ) {
        (self.workbenchID, self.rows, self.settings) = (workbenchID, rows, settings)
        name = rows?.name
        self.runner = runner
        self.readRows = readRows
    }

    // MARK: - What the views show

    /// The section's selection for `doc`: the project's own value only. An
    /// unset one shows no segment, so either pick is a click that saves it
    /// (a segmented picker ignores a click on the selected segment).
    package func reviewer(_ doc: WatchmanReviewDoc) -> WatchmanReviewer? { rows?.reviews[doc] }

    /// The section's value in force; an unknown stored one is off, as in Go.
    package var mergeChoice: WatchmanMergeChoice? {
        (rows?.autoMerge ?? settings?.autoMerge).map { WatchmanMergeChoice(rawValue: $0) ?? .off }
    }

    /// The Progress report row's value in force: the project's own, else
    /// the CLI's default; unknown while neither is read. An unknown stored
    /// one reads as the default.
    package var checkinEvery: WatchmanCheckinEvery? {
        (rows?.checkinEvery ?? settings?.checkinEvery).map(WatchmanCheckinEvery.init(stored:))
    }

    /// The Sessions at once row's value in force, read the same way.
    package var parallelSessions: WatchmanParallelSessions? {
        (rows?.parallelSessions ?? settings?.parallelSessions).map(WatchmanParallelSessions.init(stored:))
    }

    package var learningLine: String? {
        settings?.learningLine.flatMap { $0.isEmpty ? nil : $0 }
    }

    // MARK: - Reads

    /// On appear, after a write, and on Retry. A view that goes away does not
    /// cancel the read: it has already overtaken an older one, whose answer
    /// is dropped.
    package func load() async {
        await Task { await read() }.value
    }

    private func read() async {
        loadToken += 1
        let token = loadToken
        isLoading = true
        defer { if token == loadToken { isLoading = false } }
        do {
            let read = try await readRows(workbenchID)
            guard token == loadToken else { return }
            (rows, isGone, readError) = (read, read == nil, nil)
            name = read?.name ?? name
        } catch {
            guard token == loadToken else { return }
            if !(error is CancellationError) { readError = WatchmanSetupCopy.readFailed(CLIRunnerError.line(error)) }
        }
        if isGone { return }
        do {
            let data = try await runner.run(
                args: ["watchman", "settings", "get", "--workbench", String(workbenchID), "--json"], timeout: Self.timeout)
            let decoded = try JSONDecoder().decode(WatchmanProjectSettings.self, from: data)
            guard token == loadToken else { return }
            (settings, settingsError) = (decoded, nil)
        } catch {
            guard token == loadToken, !(error is CancellationError) else { return }
            settingsError = WatchmanSetupCopy.settingsFailed(CLIRunnerError.line(error))
        }
    }

    // MARK: - Writes

    /// The section's menu: the choice alone, also when it equals the default.
    @discardableResult
    package func setMerge(_ choice: WatchmanMergeChoice) async -> Bool {
        guard !isSaving else { return false }
        isSaving = true
        let failure = await write(choice, reviews: [:])
        isSaving = false
        mergeError = failure
        await load()
        return failure == nil
    }

    /// The section's row for `doc`: that key alone, at once. A failed save
    /// shows its line and the stored value.
    @discardableResult
    package func setReview(_ doc: WatchmanReviewDoc, _ reviewer: WatchmanReviewer) async -> Bool {
        guard !isSaving else { return false }
        isSaving = true
        let failure = await write(nil, reviews: [doc: reviewer])
        isSaving = false
        reviewError = failure
        await load()
        return failure == nil
    }

    /// The Progress report row: that key alone, at once, also when it equals
    /// the default. A failed save shows its line and the stored value.
    @discardableResult
    package func setCheckinEvery(_ value: WatchmanCheckinEvery) async -> Bool {
        guard !isSaving else { return false }
        isSaving = true
        let failure = await write(nil, reviews: [:], checkin: value)
        isSaving = false
        checkinError = failure
        await load()
        return failure == nil
    }

    /// The Sessions at once row: the same as the Progress report one.
    @discardableResult
    package func setParallelSessions(_ value: WatchmanParallelSessions) async -> Bool {
        guard !isSaving else { return false }
        isSaving = true
        let failure = await write(nil, reviews: [:], parallel: value)
        isSaving = false
        sessionsError = failure
        await load()
        return failure == nil
    }

    /// `watchman settings set` with what is given; its failure line, nil once
    /// saved or with nothing to save.
    private func write(
        _ choice: WatchmanMergeChoice?,
        reviews: [WatchmanReviewDoc: WatchmanReviewer],
        checkin: WatchmanCheckinEvery? = nil,
        parallel: WatchmanParallelSessions? = nil
    ) async -> String? {
        if choice == nil, reviews.isEmpty, checkin == nil, parallel == nil { return nil }
        // One value goes as --key/--value; several as --set, in one call.
        var values = WatchmanReviewDoc.allCases.compactMap { doc in reviews[doc].map { (doc.key, $0.rawValue) } }
        if let choice { values.append(("auto_merge", choice.rawValue)) }
        if let checkin { values.append(("checkin_every", checkin.rawValue)) }
        if let parallel { values.append(("parallel_sessions", parallel.rawValue)) }
        let flags = values.count == 1
            ? ["--key", values[0].0, "--value", values[0].1]
            : values.flatMap { ["--set", "\($0.0)=\($0.1)"] }
        let args = ["watchman", "settings", "set", "--workbench", String(workbenchID)] + flags
        if let failure = await call(args).failure { return WatchmanSettingsCopy.saveFailed(failure) }
        loadToken += 1
        if let choice { rows?.autoMerge = choice.rawValue }
        for (doc, reviewer) in reviews { rows?.reviews[doc] = reviewer }
        if let checkin { rows?.checkinEvery = checkin.rawValue }
        if let parallel { rows?.parallelSessions = parallel.rawValue }
        return nil
    }

    /// Removes one of the owner's limits. The rows are read again either
    /// way: a limit removed elsewhere leaves the list too.
    package func removeLimit(id: Int64) async {
        guard removing.insert(id).inserted else { return }
        defer { removing.remove(id) }
        limitNote = nil
        let outcome = await call(["watchman", "limits", "remove", "--id", String(id)])
        if let failure = outcome.failure {
            limitNote = .error(WatchmanSettingsCopy.removeFailed(failure))
        } else {
            // Exit 0 with a warning: the limit is gone, its sidecar file is old.
            let warning = outcome.stderr.split(whereSeparator: \.isNewline).first { $0.hasPrefix("warning:") }
            limitNote = warning.map { .warning(String($0)) }
            loadToken += 1
            rows?.limits.removeAll { $0.id == id }
        }
        await load()
    }

    /// "I merged it" (`anyway`: "Settle anyway") on a merge Watchman left to
    /// the owner: the refusal or the error, nil once taken.
    package func merged(item: Int64, anyway: Bool = false) async -> String? {
        await call(["watchman", "merged", "--item", String(item)] + (anyway ? ["--anyway"] : [])).failure
    }

    // MARK: - Private

    private func call(_ args: [String]) async -> (failure: String?, stderr: String) {
        do {
            let result = try await runner.capture(args: args, timeout: Self.timeout)
            if result.exitCode == 0 { return (nil, result.stderr) }
            return (CLIRunnerError.line(CLIRunnerError.nonZeroExit(code: result.exitCode, stderr: result.stderr)), result.stderr)
        } catch {
            return (CLIRunnerError.line(error), "")
        }
    }
}
