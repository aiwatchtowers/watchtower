import Foundation
import Observation

/// One project's Watchman setup: the setup card and the Watchman section of
/// Project setup. The stored rows come from the database; the pre-fill, the
/// default and the learning line from `watchman settings get`. Every write
/// is a CLI call, and the last write wins.
///
/// One instance per workbench (`WatchmanCenter.setup(workbench:)` keeps
/// them), so a draft or a running Save outlives the view, and a late answer
/// can only land in its own workbench.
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
    package private(set) var settings: WatchmanProjectSettings?
    /// The workbench was merged or deleted.
    package private(set) var isGone = false
    package private(set) var isLoading = false
    /// A failed read; what was read before stays.
    package private(set) var readError: String?
    package private(set) var settingsError: String?
    /// The card's Save or the section's merge choice runs.
    package private(set) var isSaving = false
    package private(set) var saveError: String?
    package private(set) var mergeError: String?
    /// Limits whose Remove runs.
    package private(set) var removing: Set<Int64> = []
    package private(set) var limitNote: LimitNote?

    private var picked: WatchmanMergeChoice?
    /// The owner's goal text while it differs from the one he started from.
    private var typedGoal: (base: String, text: String)?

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
        self.runner = runner
        self.readRows = readRows
    }

    // MARK: - What the views show

    /// The project has no merge choice of its own yet: the card asks.
    package var needsSetup: Bool { rows.map { $0.autoMerge == nil } ?? false }

    /// The card's selected segment: the owner's pick, else the pre-fill; nil
    /// while the CLI has not answered.
    package var choice: WatchmanMergeChoice? {
        picked ?? settings.flatMap { WatchmanMergeChoice(rawValue: $0.preFill.autoMerge) }
    }

    package var hint: String? { settings?.preFill.hint }
    package var goalText: String { typedGoal?.text ?? rows?.goal ?? "" }
    package var canSave: Bool { choice != nil && !isSaving }

    /// The section's value in force; an unknown stored one is off, as in Go.
    package var mergeChoice: WatchmanMergeChoice? {
        (rows?.autoMerge ?? settings?.autoMerge).map { WatchmanMergeChoice(rawValue: $0) ?? .off }
    }

    package var learningLine: String? {
        settings?.learningLine.flatMap { $0.isEmpty ? nil : $0 }
    }

    package func pick(_ choice: WatchmanMergeChoice) { picked = choice }

    package func setGoal(_ text: String) {
        guard text != goalText else { return }
        let base = typedGoal?.base ?? rows?.goal ?? ""
        typedGoal = text == base ? nil : (base, text)
    }

    // MARK: - Reads

    /// On appear, after a write, and on Retry.
    package func load() async {
        loadToken += 1
        let token = loadToken
        isLoading = true
        defer { if token == loadToken { isLoading = false } }
        do {
            let read = try await readRows(workbenchID)
            guard token == loadToken else { return }
            (rows, isGone, readError) = (read, read == nil, nil)
        } catch {
            guard token == loadToken else { return }
            if !(error is CancellationError) { readError = WatchmanSetupCopy.readFailed(Self.message(error)) }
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
            settingsError = WatchmanSetupCopy.settingsFailed(Self.message(error))
        }
    }

    // MARK: - Writes

    /// The card's Save: the choice and, only when the owner changed it, the
    /// goal, in one call. True once saved; otherwise the card keeps what he
    /// typed under `saveError`.
    @discardableResult
    package func save() async -> Bool {
        guard !isSaving, let choice else { return false }
        saveError = nil
        let goal = typedGoal?.text
        if let refusal = goal.flatMap(Self.refusal) {
            saveError = refusal.message
            return false
        }
        saveError = await write(choice, goal: goal)
        guard saveError == nil else { return false }
        (picked, typedGoal) = (nil, nil)
        await load()
        return true
    }

    /// The section's menu: the choice alone, also when it equals the default.
    @discardableResult
    package func setMerge(_ choice: WatchmanMergeChoice) async -> Bool {
        guard !isSaving else { return false }
        mergeError = await write(choice, goal: nil)
        guard mergeError == nil else { return false }
        await load()
        return true
    }

    /// `watchman settings set`; its failure line, nil once saved.
    private func write(_ choice: WatchmanMergeChoice, goal: String?) async -> String? {
        isSaving = true
        defer { isSaving = false }
        let args = ["watchman", "settings", "set", "--workbench", String(workbenchID),
                    "--key", "auto_merge", "--value", choice.rawValue] + (goal.map { ["--goal", $0] } ?? [])
        if let failure = await call(args).failure { return WatchmanSettingsCopy.saveFailed(failure) }
        loadToken += 1
        rows?.autoMerge = choice.rawValue
        if let goal { rows?.goal = WatchmanInstructionQueries.storedText(goal) }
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

    private static func refusal(_ goal: String) -> WatchmanGoalRefusal? {
        switch WatchmanInstructionQueries.inputRefusal(goal) {
        case .tooLarge: .tooLarge
        case .containsNUL: .containsNUL
        default: nil
        }
    }

    private func call(_ args: [String]) async -> (failure: String?, stderr: String) {
        do {
            let result = try await runner.capture(args: args, timeout: Self.timeout)
            if result.exitCode == 0 { return (nil, result.stderr) }
            return (Self.message(CLIRunnerError.nonZeroExit(code: result.exitCode, stderr: result.stderr)), result.stderr)
        } catch {
            return (Self.message(error), "")
        }
    }

    private static func message(_ error: Error) -> String {
        guard case let CLIRunnerError.nonZeroExit(code, stderr) = error else {
            let text = error.localizedDescription
            return text.split(whereSeparator: \.isNewline).first.map(String.init) ?? text
        }
        return stderr.split(whereSeparator: \.isNewline).first.map(String.init)
            ?? (code == -1 ? "timed out" : "exit code \(code)")
    }
}
