import Foundation
import GRDB
import Observation
import os

/// The editor panel's drafts, their in-place checks and saves, and the
/// confirm of unchanged bytes (spec §3.3, §6.4, §12.2). Owned by `AppState`,
/// so a save started in the panel finishes, and a draft is kept, when the
/// panel or the tab goes away.
///
/// Drafts are keyed by `Int64`: a saved automation by its id, a new draft by
/// `newDraftKey(conversationID:)` (negative). Every text change is checked
/// `checkDelay` after the bytes stop changing (`textChanged` → `check`): the
/// text is written to a private temp file and `validate` measures it; the
/// panel shows the resulting plan's hashed fields. The owner's press
/// (`commit`) saves exactly those bytes with `--confirm-hash` = that
/// validation's `approval_hash` and `--expect-content-hash` = the hash of the
/// file the draft was loaded from (AUTO-06), so a recipe changed on disk since
/// is refused, not overwritten; bytes changed since the check are checked
/// again, never saved. No auto grant is kept unless the owner checked its box
/// (AUTO-03).
@MainActor
@Observable
package final class AutomationEditorCenter {
    package enum SaveState: Equatable, Sendable {
        case validating
        /// The draft was checked: the panel shows this plan.
        case review(AutomationSavePlan)
        case saving
        case done
        case failed(String)
    }

    package enum ConfirmState: Equatable, Sendable {
        case confirming
        /// The shown hash was stale; the detail was read again.
        case stale(String)
        case done
        case failed(String)
    }

    /// Why a text sits in `keptAside`.
    package enum AsideReason: Equatable, Sendable {
        /// **Reload** brought in the file as it is now.
        case reloadedFromDisk
        /// The assistant's draft replaced the owner's edits.
        case assistantReplaced
    }

    /// The draft key of a new automation drafted in chat `conversationID`.
    nonisolated package static func newDraftKey(conversationID: Int64) -> Int64 { -conversationID }

    /// Whether `key` is a new draft's (`newDraftKey`).
    nonisolated package static func isNewDraft(_ key: Int64) -> Bool { key < 0 }

    nonisolated package static let asideAssistantReplaced = "The assistant's draft replaced your edits."
    nonisolated package static func notTurnedOn(_ message: String) -> String {
        "Saved and confirmed, but not turned on: \(message)"
    }

    nonisolated package static func confirmedNotEnabled(_ message: String) -> String {
        "Confirmed, but not enabled: \(message)"
    }

    nonisolated package static let changedOnDisk =
        "The recipe changed on disk since you opened it — reload it and review again."
    nonisolated package static func nameTaken(_ slug: String) -> String {
        "A recipe named \(slug).md already exists — pick another name."
    }
    nonisolated package static let changedAgain = "The recipe changed again — review it once more."
    /// A draft opened from a `save_automation` proposal whose file changed
    /// since the proposal (or, for a new recipe, now exists): nothing saved,
    /// the proposal still waits (owner decision, ask #1985).
    nonisolated package static let proposalChanged =
        "The recipe changed since this proposal. Decline it and ask the assistant for a new one."
    /// The draft's save landed but settling its proposal failed: the save stands.
    nonisolated package static func proposalNotSettled(_ message: String) -> String {
        "Saved, but the proposal could not be marked done: \(message)"
    }
    /// The draft's save landed but its proposal was left as it is (decided
    /// elsewhere first, or the file changed again): the save stands.
    nonisolated package static func proposalNotDecided(_ reason: String) -> String {
        "Saved. The proposal was not marked done: \(reason)."
    }
    /// **Open Draft** while a save or confirm of that automation is still running.
    nonisolated package static let proposalWhileSaving =
        "A save of this automation is still running. Open the draft again once it finishes."
    /// A proposal whose args name no file: nothing to check, nothing saved.
    nonisolated package static let proposalNoFile =
        "This proposal names no recipe file, so it can't be saved from the draft."
    /// The proposal's path holds a link, a folder or another non-regular file.
    nonisolated package static let proposalNotAFile =
        "The recipe's file is a link or not a regular file. Nothing was saved."
    /// The proposal's file exists but could not be read.
    nonisolated package static func proposalUnreadable(_ reason: String) -> String {
        "The recipe's file can't be read (\(reason)). Nothing was saved."
    }

    package private(set) var drafts: [Int64: AutomationFormModel] = [:]
    package private(set) var saving: [Int64: SaveState] = [:]
    package private(set) var confirmations: [Int64: ConfirmState] = [:]
    /// Why opening the form failed, keyed by automation id.
    package private(set) var loadErrors: [Int64: String] = [:]
    /// Why the last Auto toggle failed, keyed by automation id.
    package private(set) var autoErrors: [Int64: String] = [:]
    /// The text the owner had in the form when they reloaded a recipe that
    /// changed on disk (`reloadFromDisk`), so a reload never loses it; kept
    /// until the draft is discarded or saved.
    package private(set) var keptAside: [Int64: String] = [:]
    /// Why each `keptAside` text was put there.
    package private(set) var asideReason: [Int64: AsideReason] = [:]
    /// The automation a draft's save wrote, by draft key: a retry after
    /// "not turned on" only turns it on.
    package private(set) var savedIDs: [Int64: Int64] = [:]
    /// The newest check's `validate` result, valid or not, by draft key: the
    /// draft column shows it (its errors too) while it is of the bytes on
    /// screen (its `content_hash`).
    package private(set) var lastChecked: [Int64: AutomationsCLI.ValidateResult] = [:]
    /// The "Keep auto" boxes the owner checked, by draft key (AUTO-03):
    /// empty by default, and emptied by every check that measures a new
    /// approval hash, so a box checked under one hash is never carried to
    /// another. Only a paused grant of the shown plan can be checked.
    package private(set) var keepAuto: [Int64: Set<String>] = [:]
    /// Drafts whose save or confirm landed but whose turn-on failed: the
    /// panel offers **Turn On** (`retryTurnOn`).
    package private(set) var turnOnPending: Set<Int64> = []
    /// The draft column's chosen step, by editor key (survives navigation
    /// and closing the panel; `.collects` until the owner picks one).
    package private(set) var steps: [Int64: AutomationEditorStep] = [:]
    /// A step asked for a new draft whose key is not known yet (its chat
    /// opens first), by the draft's context id; `claimPendingStep` moves it.
    @ObservationIgnored private var pendingSteps: [String: AutomationEditorStep] = [:]
    /// Keys a Save or Confirm press holds from its first line to its end
    /// (`commit`, `confirmShown`): a second press is ignored and no proposal
    /// is linked meanwhile. Apart from `.saving`/`.confirming`, which make
    /// the page read-only only once the page's pending edit is taken in.
    @ObservationIgnored private var pressing: Set<Int64> = []
    /// The `save_automation` proposal each draft was opened from, by draft
    /// key (`linkProposal`): its save expects the proposal's file and then
    /// settles the proposal. Dropped with the draft, after the save, and by
    /// **Reload** (the draft is then the file as it is now).
    package private(set) var proposals: [Int64: SaveProposalLink] = [:]
    /// A proposal linked to a new draft whose key is not known yet, by the
    /// draft's context id; `beginNew` with that context id moves it.
    package private(set) var pendingNewProposals: [String: SaveProposalLink] = [:]
    /// A proposal linked to a saved automation's draft, by automation id:
    /// `beginEdit` moves it only once the proposal's text is in the buffer,
    /// so a draft never carries a proposal whose text it does not hold.
    package private(set) var pendingEditProposals: [Int64: SaveProposalLink] = [:]
    /// What is at a path now (`SaveProposalLink.fileState`, a test seam);
    /// always called off the main actor (it reads the file).
    @ObservationIgnored private let fileState: @Sendable (String) -> SaveProposalLink.FileState
    /// The owner's newest finished **Dry run** of the Look step, by editor
    /// key: the text it ran, when, and its result or failure.
    package private(set) var previewResults: [Int64: AutomationLookPreviewModel.Run] = [:]
    /// Editor keys whose owner **Dry run** is in flight.
    package private(set) var previewRunning: Set<Int64> = []
    /// The Look step's card picker choice, by editor key (survives
    /// navigation; the model clamps it to the cards shown).
    package private(set) var previewSelection: [Int64: Int] = [:]

    /// The approval hash `keepAuto` was checked under, by draft key.
    @ObservationIgnored private var keepAutoHash: [Int64: String] = [:]
    @ObservationIgnored private let cli: AutomationsCLI
    /// The Look step's Dry run goes through it: a draft with a start form
    /// shows the form first (D9).
    @ObservationIgnored private let launcher: AutomationRunLauncher
    @ObservationIgnored private let grants: @MainActor (Int64) async throws -> [AutomationToolGrant]
    @ObservationIgnored private let refresh: @MainActor (Int64) async -> Void
    @ObservationIgnored private let draftCache: (any DatabaseWriter)?
    @ObservationIgnored private let checkDelay: Duration
    @ObservationIgnored private let sleep: (Duration) async -> Void
    /// The text the last check validated, which `commit` writes.
    @ObservationIgnored private var validatedTexts: [Int64: String] = [:]
    /// The pending debounced check, per key.
    @ObservationIgnored private var checkTasks: [Int64: Task<Void, Never>] = [:]
    /// Bumped by every check: only the newest check's result is shown.
    @ObservationIgnored private var checkGenerations: [Int64: Int] = [:]
    /// The newest chat draft text already in (or deliberately kept out of) the buffer.
    @ObservationIgnored private var lastAdopted: [Int64: String] = [:]
    /// The buffer text right after the last load or adoption: a buffer that
    /// differs holds the owner's edits.
    @ObservationIgnored private var adoptBase: [Int64: String] = [:]
    /// A new draft's file name from the chat (`^[a-z0-9][a-z0-9-]{0,63}$`).
    @ObservationIgnored private var slugHints: [Int64: String] = [:]
    /// Drafts whose chat composer was prefilled already (`claimComposerPrefill`).
    @ObservationIgnored private var prefilled: Set<Int64> = []
    /// The `beginEdit` start text each draft adopted already.
    @ObservationIgnored private var startAdopted: [Int64: String] = [:]
    /// What each in-flight Dry run started (its form's subject): **Stop** closes that form.
    @ObservationIgnored private var previewSubjects: [Int64: StartFormSubject] = [:]
    /// The in-flight owner Dry run per key; cancelling it terminates the CLI.
    @ObservationIgnored private var previewTasks: [Int64: Task<Void, Never>] = [:]
    /// Bumped by every press and cancel: only the current press records a result.
    @ObservationIgnored private var previewGenerations: [Int64: Int] = [:]
    @ObservationIgnored private let now: () -> Date

    private static let log = Logger(subsystem: "com.watchtower.desktop", category: "automation-editor")

    /// `grants` reads an automation's auto grants; `refresh` re-reads the list
    /// and the card's detail after a write. `draftCache` is the database
    /// whose `automation_draft_cache` rows a new draft's save removes (the
    /// view model removes them in the app). `sleep` is the debounce's wait,
    /// `now` the clock of a Dry run's result and `fileState` reads a
    /// proposal's file before its draft is saved (test seams). `launcher`
    /// is the app's one start-form gate (nil: one without a panel, which
    /// refuses a draft with a form).
    package init(
        cli: AutomationsCLI,
        grants: @escaping @MainActor (Int64) async throws -> [AutomationToolGrant],
        refresh: @escaping @MainActor (Int64) async -> Void,
        draftCache: (any DatabaseWriter)? = nil,
        checkDelay: Duration = .milliseconds(500),
        sleep: @escaping (Duration) async -> Void = { try? await Task.sleep(for: $0) },
        now: @escaping () -> Date = Date.init,
        fileState: @escaping @Sendable (String) -> SaveProposalLink.FileState = SaveProposalLink.fileState(atPath:),
        launcher: AutomationRunLauncher? = nil
    ) {
        self.fileState = fileState
        self.cli = cli
        self.launcher = launcher ?? AutomationRunLauncher(cli: cli, presenter: nil)
        self.grants = grants
        self.refresh = refresh
        self.draftCache = draftCache
        self.checkDelay = checkDelay
        self.sleep = sleep
        self.now = now
    }

    // MARK: - Drafts

    /// Opens the editor panel on a saved automation: loads the recipe with
    /// `show --json` (a draft with unsaved edits is kept as it is, never
    /// replaced by the file), records the chat's newest draft text as already
    /// adopted (opening never pulls in an old cached draft), then checks it.
    /// A `startText` (an Inbox proposal's recipe) is then adopted over the
    /// loaded text, as a chat draft is: edits in a kept draft go aside. It
    /// is adopted once per draft: the panel opening again on the same text
    /// keeps the owner's edits. A proposal linked to this automation
    /// (`linkProposal`) is installed only now, with its own text adopted.
    package func beginEdit(_ id: Int64, chatNewestText: String?, startText: String? = nil) async {
        if let chatNewestText { lastAdopted[id] = chatNewestText }
        guard await load(id) else { return }
        guard let startText else {
            scheduleCheck(id)
            return
        }
        if startAdopted[id] != startText {
            // Adopted even when the chat's newest draft is this same text.
            lastAdopted[id] = nil
            adoptChatDraft(id, text: startText, slug: nil)
            // After the adoption, which clears the marker of any other text.
            startAdopted[id] = startText
        } else {
            scheduleCheck(id)
        }
        if let link = pendingEditProposals[id], link.recipeText == startText {
            pendingEditProposals[id] = nil
            proposals[id] = link
        }
    }

    /// Whether a draft is open after the load (a loaded or kept one).
    private func load(_ id: Int64) async -> Bool {
        if case .saving = saving[id] { return false }
        if drafts[id]?.buffer.isDirty == true { return true }
        saving[id] = nil
        do {
            let detail = try await cli.show(id)
            drafts[id] = AutomationFormModel(detail: detail)
            adoptBase[id] = detail.recipeText
            loadErrors[id] = nil
            // The buffer is the file now, not a start text adopted before.
            startAdopted[id] = nil
            return true
        } catch {
            loadErrors[id] = Self.message(for: error)
            return false
        }
    }

    /// A new draft (`newDraftKey`) in `scope`, saved into `recipeDir`; the
    /// buffer starts from `startText` when given (a template's or the chat's
    /// text). A draft already open is kept. A proposal linked to the draft's
    /// `contextID` (`linkProposal`) becomes this draft's.
    package func beginNew(
        key: Int64,
        scope: AutomationScopeChoice,
        recipeDir: String,
        startText: String?,
        contextID: String? = nil
    ) {
        if let contextID, let link = pendingNewProposals.removeValue(forKey: contextID) { proposals[key] = link }
        if drafts[key] != nil || saving[key] == .saving { return }
        saving[key] = nil
        loadErrors[key] = nil
        let form = AutomationFormModel(detail: AutomationDetail(newRecipeIn: recipeDir, scope: scope))
        if let startText { form.buffer.replace(text: startText) }
        drafts[key] = form
        adoptBase[key] = form.renderedText()
        scheduleCheck(key)
    }

    /// The chat's newest draft text: replaces the buffer unless it is the
    /// text already adopted. Owner edits made since the last adoption are
    /// kept aside (`keptAside`, `.assistantReplaced`) for **Restore**, unless
    /// a **Reload** aside is there: the text from before the reload stays.
    package func adoptChatDraft(_ key: Int64, text: String, slug: String?) {
        guard let form = drafts[key], saving[key] != .saving, lastAdopted[key] != text else { return }
        let current = form.renderedText()
        if current != (adoptBase[key] ?? form.detail.recipeText), current != text,
           asideReason[key] != .reloadedFromDisk {
            keptAside[key] = current
            asideReason[key] = .assistantReplaced
        }
        form.buffer.replace(text: text)
        lastAdopted[key] = text
        adoptBase[key] = text
        // Another text is in the buffer: a proposal's start text opened again
        // is adopted again (`beginEdit` sets the marker after this).
        startAdopted[key] = nil
        if let slug, slug.range(of: "^[a-z0-9][a-z0-9-]{0,63}$", options: .regularExpression) != nil {
            slugHints[key] = slug
        }
        scheduleCheck(key)
    }

    /// **Restore**: the text kept aside goes back into the buffer.
    package func restoreAside(_ key: Int64) {
        guard let form = drafts[key], let aside = keptAside[key], saving[key] != .saving else { return }
        form.buffer.replace(text: aside)
        keptAside[key] = nil
        asideReason[key] = nil
        startAdopted[key] = nil
        scheduleCheck(key)
    }

    /// Drops the draft and anything the form left in flight.
    package func discard(_ id: Int64) {
        guard saving[id] != .saving else { return }
        checkTasks[id]?.cancel()
        checkTasks[id] = nil
        cancelPreview(id)
        previewResults[id] = nil
        previewSelection[id] = nil
        drafts[id] = nil
        saving[id] = nil
        validatedTexts[id] = nil
        loadErrors[id] = nil
        keptAside[id] = nil
        asideReason[id] = nil
        lastAdopted[id] = nil
        adoptBase[id] = nil
        slugHints[id] = nil
        savedIDs[id] = nil
        lastChecked[id] = nil
        turnOnPending.remove(id)
        prefilled.remove(id)
        startAdopted[id] = nil
        keepAuto[id] = nil
        keepAutoHash[id] = nil
        proposals[id] = nil
        pendingEditProposals[id] = nil
    }

    /// The new drafts open here, by conversation id, with the name the
    /// newest check read (empty before one): the list shows each as a draft
    /// row, also when its chat never drafted and no cache file exists.
    package var openNewDraftNames: [Int64: String] {
        var names: [Int64: String] = [:]
        for key in drafts.keys where Self.isNewDraft(key) {
            names[-key] = lastChecked[key]?.name ?? ""
        }
        return names
    }

    /// A "Keep auto" box: checks or unchecks `tool`, a grant the shown plan pauses.
    package func setKeepAuto(_ key: Int64, tool: String, on: Bool) {
        guard case let .review(plan) = saving[key], plan.pausedGrants.contains(tool) else { return }
        var kept = keepAuto[key] ?? []
        if on { kept.insert(tool) } else { kept.remove(tool) }
        keepAuto[key] = kept
    }

    /// True once per draft: the New flow's text goes into its chat's
    /// composer the first time the panel opens it, never again.
    package func claimComposerPrefill(_ key: Int64) -> Bool {
        prefilled.insert(key).inserted
    }

    /// **Reload** after a save was refused because the recipe changed on
    /// disk: the form reloads the file as it is now, and the owner's text is
    /// kept aside (`keptAside`) to copy back — `beginEdit` alone never
    /// replaces a dirty draft, so without this only Discard would help.
    package func reloadFromDisk(_ id: Int64) async {
        guard !Self.isNewDraft(id), let draft = drafts[id],
              saving[id] != .saving, saving[id] != .validating else { return }
        await draft.buffer.flush()
        let aside = draft.renderedText()
        do {
            let detail = try await cli.show(id)
            keptAside[id] = aside
            asideReason[id] = .reloadedFromDisk
            // The file as it is now is no longer the proposal's.
            proposals[id] = nil
            startAdopted[id] = nil
            drafts[id] = AutomationFormModel(detail: detail)
            adoptBase[id] = detail.recipeText
            saving[id] = nil
            validatedTexts[id] = nil
            loadErrors[id] = nil
            // The reloaded text may equal the old one: nothing else would check it.
            scheduleCheck(id)
        } catch {
            saving[id] = .failed(Self.message(for: error))
        }
    }

    // MARK: - Save

    /// `validate` of `text` (`--against` for a saved automation,
    /// `--workbench` for a new workbench draft) and, when it validates, the
    /// plan the panel shows.
    private func measure(_ key: Int64, draft: AutomationFormModel, text: String) async throws
        -> (AutomationsCLI.ValidateResult, AutomationSavePlan?) {
        let detail = draft.detail
        let isNew = Self.isNewDraft(key)
        let validated = try await cli.validate(text: text, slug: detail.slug, against: isNew ? nil : key,
                                               workbench: isNew && detail.scope == "workbench" ? detail.projectID : nil)
        guard validated.ok else { return (validated, nil) }
        let plan = AutomationSavePlan.make(validated: validated, current: detail,
                                           grants: isNew ? [] : try await grants(key))
        return (validated, plan)
    }

    // MARK: - Check in place

    /// The view saw the draft's text change: the check runs `checkDelay`
    /// after the last change.
    package func textChanged(_ key: Int64) {
        scheduleCheck(key)
    }

    private func scheduleCheck(_ key: Int64) {
        checkTasks[key]?.cancel()
        let delay = checkDelay
        let sleep = sleep
        checkTasks[key] = Task { [weak self] in
            await sleep(delay)
            guard !Task.isCancelled, let self else { return }
            // Not cancelled, so still the pending task: a check started
            // directly from here on must not cancel the running one.
            checkTasks[key] = nil
            await check(key)
        }
    }

    /// Validates the draft as it is now (the page's pending keystroke
    /// flushed first): `.validating`, then `.review(plan)` or `.failed`. A
    /// result for text changed since, or overtaken by a newer check, is
    /// dropped. An unreadable recipe's banner (`currentParseError`) follows
    /// the same result.
    package func check(_ key: Int64) async {
        guard let draft = drafts[key], saving[key] != .saving else { return }
        // A check started directly overtakes the pending debounced one.
        checkTasks[key]?.cancel()
        checkTasks[key] = nil
        await draft.buffer.flush()
        // A save that started during the flush owns the state now.
        guard saving[key] != .saving else { return }
        let generation = (checkGenerations[key] ?? 0) + 1
        checkGenerations[key] = generation
        let text = draft.renderedText()
        validatedTexts[key] = nil
        saving[key] = .validating
        let outcome: Result<(AutomationsCLI.ValidateResult, AutomationSavePlan?), Error>
        do {
            outcome = .success(try await measure(key, draft: draft, text: text))
        } catch {
            outcome = .failure(error)
        }
        guard checkGenerations[key] == generation, drafts[key] === draft,
              saving[key] == .validating else { return }
        guard draft.renderedText() == text else {
            // Typed while the check ran and nothing newer is scheduled: check again.
            if checkTasks[key] == nil { scheduleCheck(key) }
            return
        }
        switch outcome {
        case let .success((validated, plan)):
            lastChecked[key] = validated
            if draft.recipeUnparsed {
                draft.currentParseError = validated.ok ? "" : validated.errors.joined(separator: "\n")
            }
            if let plan {
                validatedTexts[key] = text
                if keepAutoHash[key] != plan.validated.approvalHash {
                    keepAuto[key] = nil
                    keepAutoHash[key] = plan.validated.approvalHash
                }
                saving[key] = .review(plan)
            } else {
                saving[key] = .failed(Self.recipeErrors(validated))
            }
        case let .failure(error):
            saving[key] = .failed(Self.message(for: error))
        }
    }

    /// Whether the panel's save buttons are on: the draft was checked, it
    /// validates with every hashed field shown (AUTO-06), and the bytes on
    /// screen are the bytes checked.
    package func canSave(_ key: Int64) -> Bool {
        guard case let .review(plan) = saving[key], plan.validated.showsAllFields,
              let form = drafts[key] else { return false }
        return validatedTexts[key] == form.renderedText()
    }

    /// The panel's **Save and Turn On** / **Save and Confirm** (`turnOn`) or
    /// **Save Turned Off**: saves the checked bytes, confirming
    /// `plan.validated.approvalHash` (AUTO-06). Bytes changed since the check
    /// (the page's pending keystroke included) are checked again instead of
    /// saved. A saved automation saved turned off is disabled first; a
    /// turned-on save enables after the confirmed save. Both run whatever the
    /// loaded `enabled` says (the card may have turned it on or off since the
    /// draft was loaded); both are idempotent in Go. `setsEnabled` false (a
    /// built-in's **Save**, whose on/off is its feature keys) only saves:
    /// no disable before it and no enable after it, whatever `turnOn` says.
    ///
    /// Returns the automation THIS call saved (its turn-on may still have
    /// failed); nil when it saved nothing — refused, checked again instead,
    /// or already busy. `savedIDs` may hold an earlier press's save: a
    /// press decides on this value, never on that.
    @discardableResult
    package func commit(_ key: Int64, plan: AutomationSavePlan, turnOn: Bool, setsEnabled: Bool = true) async -> Int64? {
        guard saving[key] != .saving, saving[key] != .validating, !pressing.contains(key),
              let draft = drafts[key] else { return nil }
        // The press is reserved before its first wait, linked or not: no
        // proposal is linked to this draft until it ends. The page stays
        // editable through the flush (only `.saving` makes it read-only), so
        // an edit typed just before the press is taken in, never dropped.
        pressing.insert(key)
        defer { pressing.remove(key) }
        // A proposal's draft: the link this press saves and settles is the
        // one linked now.
        let proposal = proposals[key]
        return await performCommit(key, draft: draft, plan: plan, turnOn: turnOn, setsEnabled: setsEnabled,
                                   proposal: proposal)
    }

    /// `commit` once reserved: `proposal` is the link the press took.
    private func performCommit(
        _ key: Int64,
        draft: AutomationFormModel,
        plan: AutomationSavePlan,
        turnOn: Bool,
        setsEnabled: Bool,
        proposal: SaveProposalLink?
    ) async -> Int64? {
        await draft.buffer.flush()
        let text = draft.renderedText()
        guard case let .review(checked) = saving[key], checked.validated.approvalHash == plan.validated.approvalHash,
              plan.validated.showsAllFields, validatedTexts[key] == text else {
            await check(key)
            return nil
        }
        let isNew = Self.isNewDraft(key)
        // A proposal's file is read (off the main actor) before the disable
        // below touches the automation; busy (read-only) from here on.
        if let proposal {
            saving[key] = .saving
            if let refusal = await proposalFileCheck(proposal).refusal {
                saving[key] = .failed(refusal)
                return nil
            }
        }
        let disableFirst = setsEnabled && !isNew && !turnOn
        if disableFirst {
            saving[key] = .saving
            do {
                try await cli.setEnabled(key, false)
            } catch {
                saving[key] = .failed(Self.message(for: error))
                await refresh(key)
                return nil
            }
        }
        guard let saved = await performSave(key, draft: draft, text: text, plan: plan, proposal: proposal) else {
            if disableFirst { await refresh(key) }
            return nil
        }
        savedIDs[key] = saved.automationID
        if Self.isNewDraft(key) { await removeDraftCache(key) }
        let notSettled = await settleProposal(key, link: proposal, savedID: saved.automationID,
                                              contentHash: AutomationDraftColumnModel.contentHash(text))
        if turnOn, setsEnabled {
            do {
                try await cli.setEnabled(saved.automationID, true)
            } catch {
                let notOn = Self.notTurnedOn(Self.message(for: error))
                turnOnPending.insert(key)
                if case let .failed(autoMessage) = saving[key] {
                    saving[key] = .failed(notOn + "\n" + autoMessage)
                } else {
                    saving[key] = .failed(notOn)
                }
            }
        }
        if let notSettled {
            if case let .failed(message) = saving[key] {
                saving[key] = .failed(message + "\n" + notSettled)
            } else {
                saving[key] = .failed(notSettled)
            }
        }
        await refresh(saved.automationID)
        // Done only now: a panel watching for `.done` never closes before
        // the turn-on's outcome is known.
        if saving[key] == .saving { saving[key] = .done }
        return saved.automationID
    }

    private func enableAfterSave(_ key: Int64, _ id: Int64) async {
        saving[key] = .saving
        var outcome = SaveState.done
        do {
            try await cli.setEnabled(id, true)
            turnOnPending.remove(key)
        } catch {
            outcome = .failed(Self.notTurnedOn(Self.message(for: error)))
        }
        await refresh(id)
        saving[key] = outcome
    }

    /// **Turn On** after a save or confirm that landed but did not turn the
    /// automation on: only enables it (`.done` on success).
    package func retryTurnOn(_ key: Int64) async {
        guard turnOnPending.contains(key) else { return }
        if let savedID = savedIDs[key], saving[key] != .saving {
            await enableAfterSave(key, savedID)
            return
        }
        guard confirmations[key] != .confirming else { return }
        confirmations[key] = .confirming
        do {
            try await cli.setEnabled(key, true)
            turnOnPending.remove(key)
            await refresh(key)
            confirmations[key] = .done
        } catch {
            await refresh(key)
            confirmations[key] = .failed(Self.confirmedNotEnabled(Self.message(for: error)))
        }
    }

    /// What a **Confirm** press does to the automation's on/off switch.
    package enum SwitchIntent: Equatable, Sendable {
        /// **Confirm**: the switch stays as it is.
        case keep
        /// **Confirm and Turn On**.
        case enable
        /// **Confirm Turned Off**: switched off (a save of the text disables first).
        case disable
    }

    /// The panel's **Confirm** family for unchanged bytes: confirms the hash
    /// the panel showed, then turns it on when `turnOn`. A draft with edits
    /// is checked, not confirmed.
    package func confirmShown(_ id: Int64, plan: AutomationSavePlan, switching: SwitchIntent) async {
        // Only a screen that showed every hashed field confirms (AUTO-06).
        guard plan.validated.showsAllFields else {
            saving[id] = .failed(AutomationDraftFooter.cantShowAllHint)
            return
        }
        guard confirmations[id] != .confirming, saving[id] != .saving, !pressing.contains(id) else { return }
        // Reserved before the first wait, linked or not: no proposal is linked
        // until this press has settled. The page stays editable through the
        // flush; `.confirming` (read-only) starts after it.
        pressing.insert(id)
        defer { pressing.remove(id) }
        // A proposal's draft: confirming it is the proposal's save, with the
        // link taken now.
        let link = proposals[id]
        if let form = drafts[id] {
            await form.buffer.flush()
            // Only the text the approval on screen is of: the draft may have
            // taken in an edit, or another text of the file, while this waited.
            guard !form.buffer.isDirty, case let .review(checked) = saving[id],
                  checked.validated.approvalHash == plan.validated.approvalHash,
                  validatedTexts[id] == form.renderedText() else {
                await check(id)
                return
            }
        }
        guard let link else {
            // The draft is clean here: its base is the text on screen.
            await confirmForeign(id, shownHash: plan.validated.approvalHash,
                                 contentHash: drafts[id]?.buffer.baseContentHash ?? plan.validated.contentHash,
                                 enable: switching == .enable)
            return
        }
        confirmations[id] = .confirming
        let file = await proposalFileCheck(link)
        if let refusal = file.refusal {
            confirmations[id] = .failed(refusal)
            return
        }
        // Confirming confirms the indexed text, which is the proposal's only
        // when it is the file on disk; otherwise the text is saved (guarded),
        // with the press's switch intent: **Confirm** keeps the switch,
        // **Confirm Turned Off** disables first, **Confirm and Turn On** enables.
        guard let draft = drafts[id] else {
            confirmations[id] = nil
            return
        }
        guard draft.buffer.baseContentHash == file.diskHash else {
            confirmations[id] = nil
            await performCommit(id, draft: draft, plan: plan, turnOn: switching == .enable,
                                setsEnabled: switching != .keep, proposal: link)
            return
        }
        let contentHash = draft.buffer.baseContentHash
        guard case let .landed(turnOnFailure) = await landConfirm(id, shownHash: plan.validated.approvalHash,
                                                                  contentHash: contentHash,
                                                                  enable: switching == .enable) else { return }
        // Busy (`.confirming`) until the settle is done: only then is the
        // outcome published.
        let notSettled = await settleProposal(id, link: link, savedID: id, contentHash: contentHash)
        let failures = [turnOnFailure, notSettled].compactMap { $0 }
        confirmations[id] = failures.isEmpty ? .done : .failed(failures.joined(separator: "\n"))
    }

    private func removeDraftCache(_ key: Int64) async {
        guard let draftCache else { return }
        do {
            try await draftCache.write { try AutomationDraftCacheQueries.delete($0, conversationID: -key) }
        } catch {
            let reason = error.localizedDescription
            Self.log.error("could not remove the draft cache of conversation \(-key, privacy: .public): \(reason, privacy: .public)")
        }
    }

    /// Saves `text` with `--confirm-hash plan.validated.approvalHash`, then
    /// keeps auto for exactly `plan.keepAuto`; nil (with `saving` failed)
    /// when the save is refused. The draft is gone after a save.
    private func performSave(
        _ key: Int64,
        draft: AutomationFormModel,
        text: String,
        plan: AutomationSavePlan,
        proposal: SaveProposalLink?
    ) async -> AutomationsCLI.SaveResult? {
        saving[key] = .saving
        // A new recipe is saved at a slug made from its name, and only where
        // no file exists yet (an empty expected hash).
        let isNew = Self.isNewDraft(key)
        // A draft opened from a proposal saves the proposal's file, and only
        // while it is the file the proposal saw (ask #1985).
        // A new draft's text may come from the chat or a template, whose
        // name the form's fields do not hold: the validated name is the text's.
        let name = Self.isNewDraft(key) && !plan.validated.name.isEmpty ? plan.validated.name : draft.fields.name
        let slug = isNew ? proposal?.slug ?? slugHints[key] ?? Self.slug(forName: name) : draft.detail.slug
        // The proposal's own file, never one re-derived from a folder that
        // may have moved since (Go refuses a path outside a recipe folder).
        let path = proposal?.savePath ?? (isNew ? (draft.detail.path as NSString).appendingPathComponent("\(slug).md")
                                                : draft.detail.path)
        let expected = proposal?.expectedContentHash ?? (isNew ? "" : draft.buffer.baseContentHash)
        let saved: AutomationsCLI.SaveResult
        do {
            saved = try await cli.save(text: text, path: path,
                                       confirmHash: plan.validated.approvalHash,
                                       expectContentHash: expected)
        } catch {
            let message = Self.saveMessage(for: error)
            if proposal != nil, message == Self.changedOnDisk {
                saving[key] = .failed(Self.proposalChanged)
            } else {
                // A new recipe was never opened: a file at its slug is a name clash.
                saving[key] = .failed(isNew && message == Self.changedOnDisk ? Self.nameTaken(slug) : message)
            }
            return nil
        }
        validatedTexts[key] = nil
        keptAside[key] = nil
        asideReason[key] = nil
        var autoFailures: [String] = []
        for tool in plan.keepAuto.sorted() {
            do {
                try await cli.setAuto(saved.automationID, tool: tool, on: true, hash: saved.approvalHash)
            } catch {
                autoFailures.append("\(tool): \(Self.message(for: error))")
            }
        }
        checkTasks[key]?.cancel()
        checkTasks[key] = nil
        drafts[key] = nil
        lastChecked[key] = nil
        keepAuto[key] = nil
        keepAutoHash[key] = nil
        // `.saving` until `commit` has turned it on (or not): only then `.done`.
        if !autoFailures.isEmpty {
            saving[key] = .failed("Saved, but auto could not be kept for " + autoFailures.joined(separator: "; "))
        }
        return saved
    }

    // MARK: - Auto

    /// The form's **Auto** toggle for one write tool: `auto … on --hash
    /// <the loaded approval hash>` or `off`. An edit not saved yet is not
    /// what the grant binds: the hash is the recipe's as it is indexed.
    package func setAuto(_ id: Int64, tool: String, on: Bool) async {
        guard let detail = drafts[id]?.detail else { return }
        do {
            try await cli.setAuto(id, tool: tool, on: on, hash: on ? detail.approvalHash : nil)
            autoErrors[id] = nil
        } catch {
            autoErrors[id] = Self.message(for: error)
        }
        await refresh(id)
    }

    // MARK: - Confirm

    /// The panel's confirm of unchanged bytes (`confirmShown`):
    /// `confirm --hash <shown hash> --content-hash <the text on screen's>`. A
    /// stale hash re-reads the detail and asks the owner to review again.
    /// Returns whether the confirm landed (its turn-on may still have failed).
    @discardableResult
    package func confirmForeign(
        _ id: Int64, shownHash: String, contentHash: String, enable: Bool = false
    ) async -> Bool {
        guard confirmations[id] != .confirming else { return false }
        confirmations[id] = .confirming
        return await performConfirm(id, shownHash: shownHash, contentHash: contentHash, enable: enable)
    }

    /// `confirmForeign` once `confirmations[id]` is `.confirming`: lands the
    /// confirm and publishes its outcome.
    private func performConfirm(_ id: Int64, shownHash: String, contentHash: String, enable: Bool) async -> Bool {
        guard case let .landed(turnOnFailure) = await landConfirm(id, shownHash: shownHash, contentHash: contentHash,
                                                                  enable: enable) else {
            return false
        }
        confirmations[id] = turnOnFailure.map { .failed($0) } ?? .done
        return true
    }

    /// How a confirm ended: refused (`confirmations` already says why), or
    /// landed, with the turn-on's failure if it did not turn on.
    private enum ConfirmLanding {
        case refused
        case landed(turnOnFailure: String?)
    }

    /// The confirm (and its turn-on) while `confirmations[id]` is
    /// `.confirming`; a landed confirm leaves it `.confirming` for the caller
    /// to publish.
    private func landConfirm(
        _ id: Int64, shownHash: String, contentHash: String, enable: Bool
    ) async -> ConfirmLanding {
        do {
            try await cli.confirm(id, hash: shownHash, contentHash: contentHash)
        } catch {
            let message = Self.message(for: error)
            confirmations[id] = message.contains("approval hash does not match") ? .stale(Self.changedAgain)
                                                                               : .failed(message)
            await refresh(id)
            return .refused
        }
        var turnOnFailure: String?
        if enable {
            do {
                try await cli.setEnabled(id, true)
            } catch {
                turnOnPending.insert(id)
                turnOnFailure = Self.confirmedNotEnabled(Self.message(for: error))
            }
        }
        await refresh(id)
        return .landed(turnOnFailure: turnOnFailure)
    }

    /// A save or confirm that landed after its panel went away: nothing
    /// will open the saved card, so its finished state is dropped (with the
    /// draft) and the next Edit opens the editor on the file, not the card.
    /// Returns the automation a new draft's landed save wrote (the caller
    /// then unlists the draft, `AutomationsViewModel.draftSaved`); nil for
    /// anything else, a failed save included.
    @discardableResult
    package func settleUnwatched(_ key: Int64) -> Int64? {
        var savedNew: Int64?
        if saving[key] == .done {
            if Self.isNewDraft(key) { savedNew = savedIDs[key] }
            discard(key)
        }
        if confirmations[key] == .done {
            confirmations[key] = nil
            discard(key)
        }
        return savedNew
    }

    /// The panel is done with a confirm: its outcome is no longer shown.
    package func closeConfirmation(_ id: Int64) {
        guard confirmations[id] != .confirming else { return }
        confirmations[id] = nil
    }

    // MARK: - Look step

    /// The draft column's step for `key`; `.collects` until one is chosen.
    package func step(for key: Int64) -> AutomationEditorStep {
        steps[key] ?? .collects
    }

    package func setStep(_ step: AutomationEditorStep, for key: Int64) {
        steps[key] = step
    }

    /// Opens `target` at `step` (`AppState.openAutomationEditor(_:step:)`):
    /// a saved automation's step is set now; a new draft's waits for its key.
    package func setStep(_ step: AutomationEditorStep, for target: AutomationEditorTarget) {
        switch target {
        case let .existing(id, _): steps[id] = step
        case let .newDraft(contextID, _, _): pendingSteps[contextID] = step
        }
    }

    /// The panel knows a new draft's key: a step asked for it before applies.
    package func claimPendingStep(contextID: String, key: Int64) {
        guard let step = pendingSteps.removeValue(forKey: contextID) else { return }
        steps[key] = step
    }

    // MARK: - Proposal drafts

    /// A `save_automation` proposal's **Open Draft** (`AppState.openSaveProposalDraft`):
    /// the draft `target` opens is the proposal's — its save expects the
    /// file the proposal saw and then settles the proposal. It is installed
    /// when the draft opens with the proposal's text (`beginEdit`,
    /// `beginNew`). False, nothing linked, while a save or confirm of that
    /// automation is running: it is not this proposal's.
    @discardableResult
    package func linkProposal(_ link: SaveProposalLink, for target: AutomationEditorTarget) -> Bool {
        switch target {
        case let .existing(id, _):
            guard saving[id] != .saving, confirmations[id] != .confirming, !pressing.contains(id) else { return false }
            pendingEditProposals[id] = link
        case let .newDraft(contextID, _, _):
            pendingNewProposals[contextID] = link
        }
        return true
    }

    /// The proposal's file read now, off the main actor: `refusal` when it
    /// is not the file the proposal saw (changed, appeared, gone), not a
    /// regular file (a link is refused) or unreadable, or when the proposal
    /// names no file; else `diskHash`, the file's content hash (nil: no file,
    /// as a new recipe expects).
    private func proposalFileCheck(_ link: SaveProposalLink) async -> (refusal: String?, diskHash: String?) {
        guard let path = link.savePath else { return (Self.proposalNoFile, nil) }
        let read = fileState
        let state = await Task.detached(priority: .userInitiated) { read(path) }.value
        switch state {
        case .absent:
            return (link.existingContentHash == nil ? nil : Self.proposalChanged, nil)
        case let .regular(hash):
            return (link.existingContentHash == hash ? nil : Self.proposalChanged, hash)
        case .notARegularFile:
            return (Self.proposalNotAFile, nil)
        case let .unreadable(reason):
            return (Self.proposalUnreadable(reason), nil)
        }
    }

    /// After the save (or confirm) of `key`'s draft landed as `savedID` with
    /// the bytes hashing `contentHash`: settles the proposal it was opened
    /// from (`actions settle-draft`). A proposal decided elsewhere first, or
    /// whose file changed again, is left as it is. Returns the owner's
    /// sentence when the proposal was not marked done — the save stands —
    /// else nil.
    private func settleProposal(_ key: Int64, link: SaveProposalLink?, savedID: Int64, contentHash: String) async
        -> String? {
        guard let link else { return nil }
        // The link this press captured; a newer one (none can be linked
        // while busy) would stay.
        if proposals[key] == link { proposals[key] = nil }
        do {
            let result = try await cli.settleDraft(actionID: link.actionID, automationID: savedID,
                                                   contentHash: contentHash)
            guard result.settled else {
                let reason = result.reason.isEmpty ? "it was already \(result.status)" : result.reason
                Self.log.info("proposal #\(link.actionID, privacy: .public) left as it is: \(reason, privacy: .public)")
                return Self.proposalNotDecided(reason)
            }
            return nil
        } catch {
            let reason = Self.message(for: error)
            Self.log.error("settling proposal #\(link.actionID, privacy: .public): \(reason, privacy: .public)")
            return Self.proposalNotSettled(reason)
        }
    }

    /// The Look step's chosen card for `key`; the first until one is picked.
    package func selectedCard(for key: Int64) -> Int {
        previewSelection[key] ?? 0
    }

    package func selectCard(_ index: Int, for key: Int64) {
        previewSelection[key] = index
    }

    /// Whether the owner's Dry run of `key` is in flight.
    package func isPreviewRunning(_ key: Int64) -> Bool {
        previewRunning.contains(key)
    }

    /// The Look step's **Dry run**: `automations preview` of the draft's
    /// text as it is now (the pending keystroke flushed), after the draft's
    /// start form when it has one (D9). The center owns the run, so it and
    /// its result outlive the panel and the tab; a press while one runs is
    /// ignored. The result — or the failure, never an empty state — is kept
    /// with the text it ran; a form closed without Run keeps the last one.
    /// While only the form is up the pane is not running (no Stop): it runs
    /// once Run sends it. Any start form up (this draft's or another
    /// automation's) comes forward at the press, before any check (D15).
    package func runPreview(_ key: Int64) {
        guard let draft = drafts[key] else { return }
        if launcher.bringOpenFormForward() { return }
        guard previewTasks[key] == nil else { return }
        let generation = (previewGenerations[key] ?? 0) + 1
        previewGenerations[key] = generation
        previewRunning.insert(key)
        let target = Self.previewTarget(key, draft.detail)
        let launcher = launcher
        let task = Task { [weak self] in
            // Stopped (or superseded) across an await: start nothing.
            let current = { @MainActor in !Task.isCancelled && self?.previewGenerations[key] == generation }
            await draft.buffer.flush()
            guard current() else { return }
            let text = draft.renderedText()
            var outcome: AutomationLookPreviewModel.Run.Outcome?
            do {
                guard let subject = try await self?.previewSubject(key, draft: draft, text: text, target: target),
                      current() else { return }
                self?.previewSubjects[key] = subject
                if !subject.inputs.isEmpty { self?.previewRunning.remove(key) }
                let ran = try await launcher.run(subject) { [weak self] in
                    guard self?.previewGenerations[key] == generation else { return nil }
                    self?.previewRunning.insert(key)
                    return nil
                }
                if case let .previewed(result) = ran { outcome = .result(result) }
            } catch {
                outcome = .failure(Self.message(for: error))
            }
            guard let self, previewGenerations[key] == generation, !Task.isCancelled else { return }
            if let outcome {
                previewResults[key] = AutomationLookPreviewModel.Run(text: text, at: now(), outcome: outcome)
            }
            previewRunning.remove(key)
            previewTasks[key] = nil
            previewSubjects[key] = nil
        }
        previewTasks[key] = task
        lastPreviewTask = task
    }

    /// The newest Dry run's task, kept after a Stop (a test waits for a
    /// stopped run to end).
    @ObservationIgnored package private(set) var lastPreviewTask: Task<Void, Never>?

    /// What the Dry run of `text` starts: the draft's start form as
    /// `validate --json` read it (`fields.inputs`) — the check held for
    /// these bytes, else a check run now; a failed check fails the Dry run
    /// (it is the recipe's error). A built-in's copy takes no form: no check.
    private func previewSubject(
        _ key: Int64,
        draft: AutomationFormModel,
        text: String,
        target: (slug: String?, workbench: Int64?, builtin: String?)
    ) async throws -> StartFormSubject {
        if target.builtin != nil {
            return .preview(text: text, slug: target.slug, workbench: target.workbench, builtin: target.builtin,
                            name: draft.detail.name, fields: nil)
        }
        var validated = lastChecked[key].flatMap {
            $0.contentHash == AutomationDraftColumnModel.contentHash(text) ? $0 : nil
        }
        if validated == nil {
            let detail = draft.detail
            let isNew = Self.isNewDraft(key)
            validated = try await cli.validate(
                text: text, slug: detail.slug, against: isNew ? nil : key,
                workbench: isNew && detail.scope == "workbench" ? detail.projectID : nil)
        }
        let name = validated.map(\.name).flatMap { $0.isEmpty ? nil : $0 } ?? draft.detail.name
        return .preview(text: text, slug: target.slug, workbench: target.workbench, builtin: target.builtin,
                        name: name, fields: validated?.fields)
    }

    /// The Look step's **Stop**: cancels the in-flight Dry run, which
    /// terminates its CLI process; its start form, when it is up, closes
    /// (a Run on its way is cancelled too). The pane returns to what it
    /// showed before.
    package func cancelPreview(_ key: Int64) {
        guard let task = previewTasks[key] else { return }
        previewGenerations[key] = (previewGenerations[key] ?? 0) + 1
        task.cancel()
        if let subject = previewSubjects[key] { launcher.cancelForm(of: subject) }
        previewTasks[key] = nil
        previewSubjects[key] = nil
        previewRunning.remove(key)
    }

    /// `preview`'s flags for a draft: a built-in by its id, a saved recipe
    /// by its slug (and workbench), a new workbench draft by its workbench.
    private static func previewTarget(_ key: Int64, _ detail: AutomationDetail)
        -> (slug: String?, workbench: Int64?, builtin: String?) {
        if let builtin = detail.builtin { return (nil, nil, builtin.id) }
        let workbench = detail.scope == "workbench" && detail.projectID > 0 ? detail.projectID : nil
        return (isNewDraft(key) ? nil : detail.slug, workbench, nil)
    }

    // MARK: - Helpers

    /// A recipe slug (`^[a-z0-9][a-z0-9-]{0,63}$`) from a name: lowercase
    /// ASCII letters and digits, every other run as one hyphen.
    nonisolated package static func slug(forName name: String) -> String {
        var out = ""
        for scalar in name.lowercased().unicodeScalars {
            if ("a"..."z").contains(scalar) || ("0"..."9").contains(scalar) {
                out.unicodeScalars.append(scalar)
            } else if !out.isEmpty, !out.hasSuffix("-") {
                out += "-"
            }
        }
        let trimmed = String(out.prefix(64)).trimmingCharacters(in: CharacterSet(charactersIn: "-"))
        return trimmed.isEmpty ? "automation" : trimmed
    }

    private static func recipeErrors(_ validated: AutomationsCLI.ValidateResult) -> String {
        "The recipe has errors:\n" + validated.errors.joined(separator: "\n")
    }

    private static func saveMessage(for error: Error) -> String {
        let message = message(for: error)
        return message.contains("changed on disk since you opened it") ? changedOnDisk : message
    }

    private static func message(for error: Error) -> String {
        if case let CLIRunnerError.nonZeroExit(code, stderr) = error {
            let text = stderr.trimmingCharacters(in: .whitespacesAndNewlines)
            return text.isEmpty ? "watchtower exited with code \(code)" : text
        }
        return error.localizedDescription
    }
}

extension AutomationDetail {
    /// A new recipe's starting point: a manual recipe in `scope` with a
    /// description and a script to replace. `path` holds the directory the
    /// recipe will be saved in; the file name comes from the name at save.
    package init(newRecipeIn automationsDir: String, scope choice: AutomationScopeChoice = .personal) {
        let fields = RecipeFrontmatter(name: "New automation", trigger: .manual)
        id = 0
        slug = "new-automation"
        scope = choice.workbenchID == nil ? "personal" : "workbench"
        projectID = choice.workbenchID ?? 0
        path = automationsDir
        name = fields.name
        description = "What it does, in a sentence."
        script = "return \"done\""
        recipeText = RecipeFrontmatter.render(fields) + "\(description)\n\n```js\n\(script)\n```\n"
        triggerKind = "manual"
        triggerSpec = #"{"manual":true}"#
        permissions = []
        outputs = []
        budgetTokens = fields.budgetTokens
        budgetMinutes = fields.budgetMinutes
        concurrency = fields.concurrency
        missedPolicy = fields.missed
        pauseTimeoutHours = fields.pauseTimeoutHours
        enabled = false
        runnable = false
        needsConfirmation = true
        parseError = ""
        contentHash = ""
        approvalHash = ""
        confirmedHash = ""
        widening = []
        changes = []
        changesKnown = false
        changedBy = ""
        changedAt = nil
        autoTools = []
        llmAutoWrites = []
        feedsSourcesToLLM = false
        builtin = nil
    }
}
