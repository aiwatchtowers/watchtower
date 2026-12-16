import Foundation
import Observation

/// One project's Watchman setup: the setup card and the Watchman section of
/// Project setup. The stored rows come from the database; the pre-fill, the
/// default and the learning line from `watchman settings get`. Every write
/// is a CLI call, and the last write wins; only a goal that changed while
/// the owner typed another stops his Save once.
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
    /// The last read name: it outlives the rows of a workbench that is gone.
    package private(set) var name: String?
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
    /// The section's last failed approver save; its row shows the stored value.
    package private(set) var reviewError: String?
    /// The Progress report row's last failed save; it shows the stored value.
    package private(set) var checkinError: String?
    /// Limits whose Remove runs.
    package private(set) var removing: Set<Int64> = []
    package private(set) var limitNote: LimitNote?

    /// The card's last Save failed, and what it was about would go unseen if
    /// the card hid: a goal or a pick not stored, or a workbench that is gone.
    private var holdsCard = false
    private var picked: WatchmanMergeChoice?
    private var reviewPicked: [WatchmanReviewDoc: WatchmanReviewer] = [:]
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
        name = rows?.name
        self.runner = runner
        self.readRows = readRows
    }

    // MARK: - What the views show

    /// The project has no merge choice of its own yet: the card asks.
    package var needsSetup: Bool { rows.map { $0.autoMerge == nil } ?? false }

    /// The card is drawn: it asks, or it still has a failed Save to show
    /// after another device answered or the workbench went away.
    package var showsCard: Bool { needsSetup || holdsCard }
    /// The last Save failed and its line is still to be read.
    package var holdsFailedSave: Bool { holdsCard }

    /// The card's selected segment: the owner's pick, else the project's own
    /// value, else the pre-fill; nil while the CLI has not answered.
    package var choice: WatchmanMergeChoice? {
        if let picked { return picked }
        if rows?.autoMerge != nil { return mergeChoice }
        return settings.flatMap { WatchmanMergeChoice(rawValue: $0.preFill.autoMerge) }
    }

    /// About the pre-fill, so only while the card shows one.
    package var hint: String? { needsSetup ? settings?.preFill.hint : nil }

    // MARK: Who approves

    /// The documents the card asks about: those the project has not stored.
    package var cardReviewDocs: [WatchmanReviewDoc] {
        guard let rows else { return [] }
        return WatchmanReviewDoc.allCases.filter { rows.reviews[$0] == nil }
    }

    /// A card row's selection: the owner's pick, else the project's own
    /// value, else the pre-fill; nil while the CLI has not answered.
    package func reviewChoice(_ doc: WatchmanReviewDoc) -> WatchmanReviewer? {
        reviewPicked[doc] ?? rows?.reviews[doc] ?? settings?.reviewPreFill(doc)
    }

    package func pickReview(_ doc: WatchmanReviewDoc, _ reviewer: WatchmanReviewer) { reviewPicked[doc] = reviewer }

    /// About the review rows' pre-fill, while the card asks about any.
    package var reviewHint: String? { cardReviewDocs.isEmpty ? nil : settings?.reviewHint }

    /// The section's selection for `doc`: the project's own value only. An
    /// unset one shows no segment, so either pick is a click that saves it
    /// (a segmented picker ignores a click on the selected segment).
    package func reviewer(_ doc: WatchmanReviewDoc) -> WatchmanReviewer? { rows?.reviews[doc] }
    package var goalText: String { typedGoal?.text ?? rows?.goal ?? "" }
    /// A pre-fill the owner did not pick is saved only while it is current:
    /// not during a reread and not after a failed one. A project's own value
    /// is not written back, so it needs no check.
    package var canSave: Bool {
        guard !isSaving, !isGone else { return false }
        let current = settings != nil && !isLoading && settingsError == nil
        let reviewsReady = cardReviewDocs.allSatisfy { reviewPicked[$0] != nil } || current
        return reviewsReady && (picked != nil || rows?.autoMerge != nil || (choice != nil && current))
    }

    /// The section's value in force; an unknown stored one is off, as in Go.
    package var mergeChoice: WatchmanMergeChoice? {
        (rows?.autoMerge ?? settings?.autoMerge).map { WatchmanMergeChoice(rawValue: $0) ?? .off }
    }

    /// The Progress report row's value in force: the project's own, else
    /// the CLI's default; unknown while neither is read. An unknown stored
    /// one is off, as in Go.
    package var checkinEvery: WatchmanCheckinEvery? {
        (rows?.checkinEvery ?? settings?.checkinEvery).map(WatchmanCheckinEvery.init(stored:))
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

    /// The card's view went away: the failed Save's line goes, and with a card
    /// that only it kept, the drafts. A Save still running keeps them; if it
    /// fails, the next visit shows it once.
    package func leaveCard() {
        guard !isSaving else { return }
        if !needsSetup { (picked, typedGoal, reviewPicked) = (nil, nil, [:]) }
        (holdsCard, saveError) = (false, nil)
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

    /// The card's Save: the choice and, only when the owner changed it, the
    /// goal, in one call. Once this model has read the project's own choice,
    /// only a pick of the owner's replaces it; one stored since the last read
    /// is replaced by the pre-fill the card showed. True once saved; otherwise
    /// the card keeps what he picked and typed under `saveError`.
    @discardableResult
    package func save() async -> Bool {
        guard canSave else { return false }
        let value = picked ?? (rows?.autoMerge == nil ? choice : nil)
        let reviews = Dictionary(uniqueKeysWithValues: cardReviewDocs.compactMap { doc in reviewChoice(doc).map { (doc, $0) } })
        saveError = nil
        if let refusal = (typedGoal?.text).flatMap(Self.refusal) {
            (saveError, holdsCard) = (refusal.message, true)
            return false
        }
        isSaving = true
        var failure = await goalConflict()
        if failure == nil { failure = await write(value, reviews: reviews, goal: typedGoal?.text) }
        isSaving = false
        (saveError, holdsCard) = (failure, failure != nil)
        if failure == nil { (picked, typedGoal, reviewPicked) = (nil, nil, [:]) }
        // After a failure too: a call that timed out may have saved.
        await load()
        releaseCard()
        return failure == nil
    }

    /// The section's menu: the choice alone, also when it equals the default.
    /// It answers the card's question, so the card's pick goes; a goal typed
    /// there stays.
    @discardableResult
    package func setMerge(_ choice: WatchmanMergeChoice) async -> Bool {
        guard !isSaving else { return false }
        isSaving = true
        let failure = await write(choice, reviews: [:], goal: nil)
        isSaving = false
        mergeError = failure
        if failure == nil { picked = nil }
        await load()
        releaseCard()
        return failure == nil
    }

    /// The section's row for `doc`: that key alone, at once. It answers the
    /// card's question for it, so the card's pick goes. A failed save shows
    /// its line and the stored value.
    @discardableResult
    package func setReview(_ doc: WatchmanReviewDoc, _ reviewer: WatchmanReviewer) async -> Bool {
        guard !isSaving else { return false }
        isSaving = true
        let failure = await write(nil, reviews: [doc: reviewer], goal: nil)
        isSaving = false
        reviewError = failure
        if failure == nil { reviewPicked[doc] = nil }
        await load()
        releaseCard()
        return failure == nil
    }

    /// The Progress report row: that key alone, at once, also when it equals
    /// the default. A failed save shows its line and the stored value.
    @discardableResult
    package func setCheckinEvery(_ value: WatchmanCheckinEvery) async -> Bool {
        guard !isSaving else { return false }
        isSaving = true
        let failure = await write(nil, reviews: [:], checkin: value, goal: nil)
        isSaving = false
        checkinError = failure
        await load()
        return failure == nil
    }

    /// Nothing is held once the rows have the owner's pick and his goal: a
    /// Save that reported a failure had landed.
    private func releaseCard() {
        if isGone { return }
        let goalStored = typedGoal.map { WatchmanInstructionQueries.storedText($0.text) == rows?.goal } ?? true
        let pickStored = picked.map { $0.rawValue == rows?.autoMerge } ?? true
        let reviewsStored = reviewPicked.allSatisfy { rows?.reviews[$0.key] == $0.value }
        if goalStored, pickStored, reviewsStored { holdsCard = false }
    }

    /// Why a typed goal must not be written now: the stored one changed since
    /// the owner started typing, or cannot be read. A changed one becomes the
    /// new base, so the next Save replaces it on purpose; the rows read with
    /// it are shown, so that Save never takes a pre-fill they replaced.
    private func goalConflict() async -> String? {
        guard let typed = typedGoal else { return nil }
        let read: WatchmanProjectRows
        do {
            guard let found = try await readRows(workbenchID) else { return WatchmanSettingsCopy.goalBenchGone }
            read = found
        } catch {
            return WatchmanSettingsCopy.saveFailed(CLIRunnerError.line(error))
        }
        // His own text is there after a Save that timed out but landed.
        if read.goal == typed.base || read.goal == WatchmanInstructionQueries.storedText(typed.text) { return nil }
        typedGoal = (read.goal, typed.text)
        rows = read
        return WatchmanSetupCopy.goalChanged
    }

    /// `watchman settings set` with what is given; its failure line, nil once
    /// saved or with nothing to save.
    private func write(
        _ choice: WatchmanMergeChoice?,
        reviews: [WatchmanReviewDoc: WatchmanReviewer],
        checkin: WatchmanCheckinEvery? = nil,
        goal: String?
    ) async -> String? {
        if choice == nil, reviews.isEmpty, checkin == nil, goal == nil { return nil }
        // One value goes as --key/--value; several as --set, in one call.
        var values = WatchmanReviewDoc.allCases.compactMap { doc in reviews[doc].map { (doc.key, $0.rawValue) } }
        if let choice { values.append(("auto_merge", choice.rawValue)) }
        if let checkin { values.append(("checkin_every", checkin.rawValue)) }
        let flags = values.count == 1
            ? ["--key", values[0].0, "--value", values[0].1]
            : values.flatMap { ["--set", "\($0.0)=\($0.1)"] }
        let args = ["watchman", "settings", "set", "--workbench", String(workbenchID)] + flags
            + (goal.map { ["--goal", $0] } ?? [])
        if let failure = await call(args).failure { return WatchmanSettingsCopy.saveFailed(failure) }
        loadToken += 1
        if let choice { rows?.autoMerge = choice.rawValue }
        for (doc, reviewer) in reviews { rows?.reviews[doc] = reviewer }
        if let checkin { rows?.checkinEvery = checkin.rawValue }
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
            return (CLIRunnerError.line(CLIRunnerError.nonZeroExit(code: result.exitCode, stderr: result.stderr)), result.stderr)
        } catch {
            return (CLIRunnerError.line(error), "")
        }
    }
}
