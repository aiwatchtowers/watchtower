import Foundation
import GRDB
import WatchtowerCore

/// The New Target sheet's two buttons (quiet start, part 3). **Create** writes
/// the target as written — first line the title, the rest the Intent — with no
/// AI call and no due date. **Brainstorm** creates it the same way first and
/// only then hands the text to the target's chat through `TargetBriefCenter`
/// (TGT-BRIEF-02: the row never waits for the assistant).
///
/// The sheet owns this model and cannot be closed while a create is being
/// saved; what outlives the sheet — the brainstorm's chat run — lives in the
/// app-wide centre.
@MainActor
@Observable
final class TargetCreationModel {
    /// A create is being saved: a second press is ignored meanwhile.
    private(set) var isCreating = false
    /// Why the last create failed; nil once the next one starts.
    private(set) var errorText: String?

    @ObservationIgnored private let database: @MainActor () -> DatabaseManager?
    @ObservationIgnored private let briefCenter: TargetBriefCenter
    @ObservationIgnored private let now: () -> Date

    /// `database` is asked at each create: the sheet can be open before the
    /// database is.
    init(
        database: @escaping @MainActor () -> DatabaseManager?,
        briefCenter: TargetBriefCenter,
        now: @escaping () -> Date = Date.init
    ) {
        self.database = database
        self.briefCenter = briefCenter
        self.now = now
    }

    /// Saves `text` as a target. Nil when the text is blank or another create
    /// is being saved (both without a reason), and when the write failed
    /// (`errorText` says why; the caller still holds the text).
    func create(_ text: String, prefill: TargetPrefill?) async -> Target? {
        await insert(text, prefill: prefill)?.target
    }

    /// Creates the target as `create` does, then starts its brainstorm with
    /// the text as written. The chat is chosen when the queued job starts.
    func brainstorm(_ text: String, prefill: TargetPrefill?) async -> Target? {
        guard let (target, written) = await insert(text, prefill: prefill) else { return nil }
        briefCenter.startBrief(target: target, text: written)
        return target
    }

    private func insert(_ text: String, prefill: TargetPrefill?) async -> (target: Target, text: String)? {
        guard !isCreating else { return nil }
        let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return nil }
        errorText = nil
        guard let manager = database() else {
            errorText = "Database not available"
            return nil
        }
        isCreating = true
        defer { isCreating = false }

        let parts = TargetComposerLogic.split(trimmed)
        let today = Self.day(now())
        let sourceType = prefill?.sourceType ?? "manual"
        let sourceID = prefill?.sourceID ?? ""
        let secondaryLinks = prefill?.secondaryLinks ?? []
        let parentID = prefill?.parentID
        do {
            let target = try await manager.dbPool.write { db -> Target in
                // A sub-target takes its parent's level and planning period,
                // as one the assistant creates does. No parent: day, today.
                var level = "day"
                var periodStart = today
                var periodEnd = today
                if let parentID, let parent = try TargetQueries.fetchByID(db, id: parentID) {
                    level = parent.level
                    periodStart = parent.periodStart
                    periodEnd = parent.periodEnd
                }
                let id = try TargetQueries.create(
                    db,
                    text: parts.title,
                    intent: parts.intent,
                    level: level,
                    periodStart: periodStart,
                    periodEnd: periodEnd,
                    parentId: parentID,
                    sourceType: sourceType,
                    sourceID: sourceID,
                    secondaryLinks: secondaryLinks
                )
                // Read in the creating transaction: a row that cannot be
                // read back is not created, so a retry never makes a second.
                guard let created = try TargetQueries.fetchByID(db, id: id) else { throw TargetNotFoundError(id: id) }
                return created
            }
            return (target, trimmed)
        } catch {
            errorText = error.localizedDescription
            return nil
        }
    }

    private static func day(_ date: Date) -> String {
        let formatter = DateFormatter()
        formatter.dateFormat = "yyyy-MM-dd"
        formatter.locale = Locale(identifier: "en_US_POSIX")
        return formatter.string(from: date)
    }
}

/// Where the owner lands after the New Target sheet (the spec's "After Create"
/// table): one outcome per place the sheet was opened from and button pressed.
enum TargetCreationLanding {
    /// Where the sheet was opened from.
    enum Origin {
        case targets
        case subTarget
        case digest
    }

    enum Action {
        case create
        case brainstorm
    }

    enum Outcome: Equatable {
        /// The screen the sheet was opened over stays as it is.
        case stay
        /// Targets, the new target, on Details.
        case openDetails
        /// Targets, the new target, on Assistant.
        case openAssistant
    }

    static func outcome(from origin: Origin, action: Action) -> Outcome {
        switch (action, origin) {
        // C12: a brainstorm's first question waits in the new target's chat.
        case (.brainstorm, _): return .openAssistant
        case (.create, .targets): return .openDetails
        case (.create, .subTarget), (.create, .digest): return .stay
        }
    }

    /// Carries `outcome` out through the app's own target navigation. Details
    /// or Assistant is the page's choice when it appears (`opensOnAssistant`).
    @MainActor
    static func land(_ outcome: Outcome, on targetID: Int, in appState: AppState) {
        switch outcome {
        case .stay: break
        case .openDetails, .openAssistant: appState.navigateToTarget(targetID)
        }
    }

    /// A target's page opens on Assistant while its brainstorm waits, runs or
    /// has failed (the reason is shown there); otherwise on Details.
    @MainActor
    static func opensOnAssistant(_ targetID: Int, center: TargetBriefCenter) -> Bool {
        switch center.phase(for: targetID) {
        case .queued, .briefing, .failed: return true
        case .idle: return false
        }
    }
}

/// The row the Targets list scrolls to when a target is opened from outside
/// the list (after Create, from a digest's Open). A row a filter or a search
/// hides is not scrolled to; the target still opens, and the filter stays.
struct TargetListScroll: Equatable {
    /// The row to bring into view; nil when the list does not show it.
    private(set) var rowID: Int?
    /// Changes with every request, so the same row can be scrolled to again.
    private(set) var request = 0

    /// Reads the list again (a target created a moment ago is not in it yet),
    /// then asks for `targetID`'s row if the list shows it.
    @MainActor
    mutating func open(_ targetID: Int, in viewModel: TargetsViewModel) {
        viewModel.load()
        let shown = (viewModel.todayTargets + viewModel.allTargets).contains { $0.id == targetID }
        rowID = shown ? targetID : nil
        request += 1
    }
}

/// A digest's "Target created" line: the target last created from that digest,
/// shown until the digest is closed or another target is created from it.
struct TargetCreatedLine: Equatable {
    private var sourceID: Int?
    private var createdID: Int?

    mutating func created(_ targetID: Int, from sourceID: Int) {
        self.sourceID = sourceID
        createdID = targetID
    }

    /// The target the line of `sourceID` opens; nil for any other digest.
    func targetID(in sourceID: Int) -> Int? {
        self.sourceID == sourceID ? createdID : nil
    }
}

/// The Brainstorm button on a target's page (D10), app-wide so a press
/// survives leaving the page: it saves the Intent still being typed, then
/// starts the brainstorm with the current title and Intent.
@MainActor
@Observable
final class TargetPageBrainstorm {
    /// Targets whose Intent a press is saving right now.
    private(set) var saving: Set<Int> = []
    /// Why a target's last press started nothing.
    private var errors: [Int: String] = [:]

    /// The button is there while the target is open: not done, not dismissed.
    static func isOffered(for target: Target) -> Bool {
        !["done", "dismissed"].contains(target.status)
    }

    /// Disabled while this target's brainstorm waits to start or its first
    /// reply is being written, and while a press is saving the Intent.
    func isDisabled(_ targetID: Int, center: TargetBriefCenter) -> Bool {
        saving.contains(targetID) || center.isWorking(targetID)
    }

    func error(for targetID: Int) -> String? {
        errors[targetID]
    }

    /// Saves `typedIntent` when it differs from the stored one (`saveIntent`
    /// answers nil, or why it could not), then starts the brainstorm.
    /// - Returns: true when it started: the page goes to Assistant. False
    ///   when the press was ignored or the Intent could not be saved; then
    ///   nothing is sent and `error(for:)` says why.
    func start(
        target: Target,
        typedIntent: String,
        center: TargetBriefCenter,
        saveIntent: (String) async -> String?
    ) async -> Bool {
        guard !isDisabled(target.id, center: center) else { return false }
        errors[target.id] = nil
        let intent = typedIntent.trimmingCharacters(in: .whitespacesAndNewlines)
        if intent != target.intent {
            saving.insert(target.id)
            let failure = await saveIntent(intent)
            saving.remove(target.id)
            if let failure {
                errors[target.id] = failure
                return false
            }
        }
        center.startBrief(target: target,
                          text: TargetComposerLogic.brainstormText(title: target.text, intent: intent))
        return true
    }
}

/// The brainstorm's chat could not be handed out: the tab could not be
/// created, or the target's chats could not be read. Nothing was sent.
struct TargetBrainstormChatError: LocalizedError {
    /// The container's own reason, when it gave one.
    let reason: String?

    var errorDescription: String? {
        (reason ?? "The brainstorm's chat could not be opened.") + " Press Brainstorm again."
    }
}
