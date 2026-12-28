import XCTest
@testable import WatchtowerCore

/// A CLI double answering by subcommand (`args[1]`) and recording every call.
private final class ProposalDraftRunner: CLIRunnerProtocol, @unchecked Sendable {
    typealias Handler = @Sendable ([String]) async throws -> Data

    private let lock = NSLock()
    private var handlers: [String: Handler] = [:]
    private var log: [[String]] = []

    func on(_ subcommand: String, _ handler: @escaping Handler) {
        lock.withLock { handlers[subcommand] = handler }
    }

    private var inputs: [(sub: String, text: String)] = []

    func calls(_ subcommand: String) -> [[String]] {
        lock.withLock { log.filter { $0.count > 1 && $0[1] == subcommand } }
    }

    /// The stdin text of each call of `subcommand`, in order.
    func stdins(_ subcommand: String) -> [String] {
        lock.withLock { inputs.filter { $0.sub == subcommand }.map(\.text) }
    }

    func run(args: [String]) async throws -> Data {
        let sub = args.count > 1 ? args[1] : ""
        let handler = lock.withLock {
            log.append(args)
            return handlers[sub]
        }
        return try await handler?(args) ?? Data()
    }

    func run(args: [String], stdin: Data) async throws -> Data {
        lock.withLock { inputs.append((args.count > 1 ? args[1] : "", String(bytes: stdin, encoding: .utf8) ?? "")) }
        return try await run(args: args)
    }
}

/// The recipe files as the editor reads them before a proposal's save: a
/// state per path (absent when unset), and whether each read ran on the
/// main thread.
private final class FakeRecipeFiles: @unchecked Sendable {
    private let lock = NSLock()
    private var states: [String: SaveProposalLink.FileState] = [:]
    private var reads: [Bool] = []

    subscript(path: String) -> SaveProposalLink.FileState? {
        get { lock.withLock { states[path] } }
        set { lock.withLock { states[path] = newValue } }
    }

    /// Whether each read so far ran on the main thread.
    var readsOnMain: [Bool] { lock.withLock { reads } }

    func state(_ path: String) -> SaveProposalLink.FileState {
        lock.withLock {
            reads.append(Thread.isMainThread)
            return states[path] ?? .absent
        }
    }
}

/// What a fake saw while the code under test was suspended in it: each
/// probe runs inside the fake (no gate to wait on, so a press that never
/// reaches the fake leaves `results` empty instead of hanging the test).
@MainActor
private final class Probes {
    var results: [Bool] = []
}

/// Open Draft on a `save_automation` proposal (owner decision, ask #1985):
/// the draft's save refuses a recipe changed since the proposal, and a
/// landed save settles the proposal (`actions settle-draft`); nothing else does.
@MainActor
final class AutomationProposalDraftTests: XCTestCase {
    private var runner: ProposalDraftRunner!
    private var files: FakeRecipeFiles!

    private static let editPath = "/acme/automations/digest.md"
    private static let proposedText = AutomationEditFixtures.recipe + "One more line.\n"
    private let editLink = SaveProposalLink(actionID: 41, path: editPath, existingContentHash: "c-proposed",
                                            recipeText: proposedText)
    private let newLink = SaveProposalLink(actionID: 42, path: "/acme/automations/mail-digest.md",
                                           existingContentHash: nil, recipeText: AutomationEditFixtures.recipe)
    /// A proposal whose text is the file's as it is (nothing to save, only to confirm).
    private let sameTextLink = SaveProposalLink(actionID: 41, path: editPath, existingContentHash: "c-proposed",
                                                recipeText: AutomationEditFixtures.recipe)
    private static let changedOnDisk = CLIRunnerError.nonZeroExit(
        code: 1, stderr: "not saved: /acme/automations/digest.md changed on disk since you opened it")

    override func setUp() async throws {
        try await super.setUp()
        setUpRunner()
    }

    /// A fresh runner and files: the default answers.
    private func setUpRunner() {
        runner = ProposalDraftRunner()
        files = FakeRecipeFiles()
        files[Self.editPath] = .regular(contentHash: "c-proposed")
        runner.on("validate") { _ in try AutomationEditFixtures.validateJSON(approval: "h2") }
        runner.on("save") { args in
            let path = Self.flag("--path", in: args) ?? ""
            return Data(#"{"automation_id":7,"path":"\#(path)","approval_hash":"h2","confirmed":true}"#.utf8)
        }
        runner.on("settle-draft") { _ in Data(#"{"settled":true,"status":"applied","reason":""}"#.utf8) }
    }

    /// An editor whose debounced checks never fire: the tests check by hand.
    private func makeEditor() -> AutomationEditorCenter {
        let sleep: (Duration) async -> Void = { _ in try? await Task.sleep(for: .seconds(3600)) }
        let files = self.files ?? FakeRecipeFiles()
        return AutomationEditorCenter(cli: AutomationsCLI(runner: runner), grants: { _ in [] },
                                      refresh: { _ in }, sleep: sleep, fileState: files.state)
    }

    /// Automation 7 (its file loaded with `loadedHash`) opened from `link`,
    /// with `startText` adopted and checked.
    private func openEdit(
        _ editor: AutomationEditorCenter,
        link: SaveProposalLink?,
        loadedHash: String = "c-proposed",
        loadedText: String = AutomationEditFixtures.recipe,
        startText: String = proposedText
    ) async throws -> AutomationSavePlan {
        runner.on("show") { _ in try AutomationEditFixtures.showJSON(contentHash: loadedHash, text: loadedText) }
        if let link { XCTAssertTrue(editor.linkProposal(link, for: .existing(7, startText: startText))) }
        await editor.beginEdit(7, chatNewestText: nil, startText: startText)
        return try await checkedPlan(editor, 7)
    }

    private func checkedPlan(_ editor: AutomationEditorCenter, _ key: Int64) async throws -> AutomationSavePlan {
        await editor.check(key)
        guard case let .review(plan) = editor.saving[key] else {
            XCTFail("expected a checked plan, got \(String(describing: editor.saving[key]))")
            throw CancellationError()
        }
        return plan
    }

    /// A new draft keyed by conversation 9, opened from `newLink` in `recipeDir`.
    private func openNew(_ editor: AutomationEditorCenter,
                         recipeDir: String = "/acme/automations") async throws -> (Int64, AutomationSavePlan) {
        let key = AutomationEditorCenter.newDraftKey(conversationID: 9)
        XCTAssertTrue(editor.linkProposal(newLink, for: .newDraft(contextID: "draft-p", scope: .personal,
                                                                  startText: newLink.recipeText)))
        editor.beginNew(key: key, scope: .personal, recipeDir: recipeDir, startText: newLink.recipeText,
                        contextID: "draft-p")
        return (key, try await checkedPlan(editor, key))
    }

    /// The value after `name` in a recorded call's args.
    nonisolated private static func flag(_ name: String, in args: [String]) -> String? {
        guard let index = args.firstIndex(of: name), index + 1 < args.count else { return nil }
        return args[index + 1]
    }

    private func expectedHash(of call: [String]) -> String? {
        Self.flag("--expect-content-hash", in: call)
    }

    // MARK: - Refused

    /// The file changed after the proposal (whether before or after Open
    /// Draft): read before anything runs, so **Save Turned Off** never
    /// switches the automation off for a save that is refused. No save, no
    /// settle; the draft and the link stay.
    func testRecipeChangedSinceTheProposalIsRefusedBeforeTheDisable() async throws {
        let editor = makeEditor()
        let plan = try await openEdit(editor, link: editLink)
        files[Self.editPath] = .regular(contentHash: "c-now")

        let saved = await editor.commit(7, plan: plan, turnOn: false)

        XCTAssertNil(saved)
        XCTAssertEqual(editor.saving[7], .failed(AutomationEditorCenter.proposalChanged))
        XCTAssertEqual(runner.calls("disable"), [], "the automation's switch is not touched")
        XCTAssertEqual(runner.calls("save"), [])
        XCTAssertEqual(runner.calls("settle-draft"), [], "a refused save settles nothing")
        XCTAssertNotNil(editor.drafts[7], "the owner's draft is kept")
        XCTAssertEqual(editor.proposals[7], editLink, "still the proposal's draft: the row stays pending")
    }

    /// The file changes between the read and the write: the save expects
    /// the proposal's hash, Go refuses it (`save --expect-content-hash`: the
    /// file is not written) and the proposal's sentence is shown.
    func testRecipeChangedRightBeforeTheWriteIsRefused() async throws {
        let editor = makeEditor()
        runner.on("save") { _ in throw Self.changedOnDisk }
        let plan = try await openEdit(editor, link: editLink)

        let saved = await editor.commit(7, plan: plan, turnOn: true)

        XCTAssertNil(saved)
        XCTAssertEqual(editor.saving[7], .failed(AutomationEditorCenter.proposalChanged))
        XCTAssertEqual(runner.calls("save").compactMap(expectedHash), ["c-proposed"])
        XCTAssertEqual(runner.calls("settle-draft"), [])
        XCTAssertEqual(editor.proposals[7], editLink)
    }

    /// A new-recipe proposal whose file now exists: refused with the
    /// proposal's sentence (not "pick another name"), nothing written.
    func testNewRecipeWhoseFileNowExistsIsRefused() async throws {
        let editor = makeEditor()
        files[newLink.path] = .regular(contentHash: "c-someone-elses")
        let (key, plan) = try await openNew(editor)

        await editor.commit(key, plan: plan, turnOn: false)

        XCTAssertEqual(editor.saving[key], .failed(AutomationEditorCenter.proposalChanged))
        XCTAssertEqual(runner.calls("save"), [])
        XCTAssertEqual(runner.calls("settle-draft"), [])
    }

    /// The draft's folder (the workbench's home now) is not where the
    /// proposal saves: the save goes to the proposal's own file, expected
    /// absent, so a moved folder is refused by Go before any write instead of
    /// a file landing elsewhere.
    func testNewRecipeSavesAtTheProposalsOwnFile() async throws {
        let editor = makeEditor()
        let (key, plan) = try await openNew(editor, recipeDir: "/acme/moved/.watchtower/automations")

        await editor.commit(key, plan: plan, turnOn: false)

        let call = try XCTUnwrap(runner.calls("save").first)
        XCTAssertEqual(Self.flag("--path", in: call), newLink.path)
        XCTAssertEqual(expectedHash(of: call), "", "a new recipe's file must not exist")
    }

    /// A link (or a folder) at the proposal's path is never saved over:
    /// refused before the disable, nothing written.
    func testALinkAtThePathIsRefusedBeforeTheDisable() async throws {
        let editor = makeEditor()
        let plan = try await openEdit(editor, link: editLink)
        files[Self.editPath] = .notARegularFile

        await editor.commit(7, plan: plan, turnOn: false)

        XCTAssertEqual(editor.saving[7], .failed(AutomationEditorCenter.proposalNotAFile))
        XCTAssertEqual(runner.calls("disable"), [])
        XCTAssertEqual(runner.calls("save"), [])
    }

    /// A file that is there but cannot be read is not a missing file: it is
    /// refused with its reason, never treated as absent.
    func testAnUnreadableFileIsRefusedWithItsReason() async throws {
        let editor = makeEditor()
        let (key, plan) = try await openNew(editor)
        files[newLink.path] = .unreadable("Permission denied")

        await editor.commit(key, plan: plan, turnOn: false)

        XCTAssertEqual(editor.saving[key], .failed(AutomationEditorCenter.proposalUnreadable("Permission denied")))
        XCTAssertEqual(runner.calls("save"), [])
    }

    /// A proposal naming no file fails closed: nothing is saved anywhere.
    func testAProposalWithoutAFileIsRefused() async throws {
        let editor = makeEditor()
        let noFile = SaveProposalLink(actionID: 43, path: "", existingContentHash: "c-proposed",
                                      recipeText: Self.proposedText)
        let plan = try await openEdit(editor, link: noFile)

        await editor.commit(7, plan: plan, turnOn: true)

        XCTAssertEqual(editor.saving[7], .failed(AutomationEditorCenter.proposalNoFile))
        XCTAssertEqual(runner.calls("save"), [])
    }

    /// The file is read off the main actor.
    func testTheFileIsReadOffTheMainActor() async throws {
        let editor = makeEditor()
        let plan = try await openEdit(editor, link: editLink)

        await editor.commit(7, plan: plan, turnOn: true)

        XCTAssertFalse(files.readsOnMain.isEmpty)
        XCTAssertEqual(files.readsOnMain.filter { $0 }, [], "no read on the main thread")
    }

    // MARK: - Settled

    func testLandedSaveSettlesTheProposal() async throws {
        let editor = makeEditor()
        let plan = try await openEdit(editor, link: editLink)

        let saved = await editor.commit(7, plan: plan, turnOn: false)

        XCTAssertEqual(saved, 7)
        XCTAssertEqual(editor.saving[7], .done)
        XCTAssertEqual(runner.calls("save").compactMap(expectedHash), ["c-proposed"])
        XCTAssertEqual(runner.calls("settle-draft"),
                       [["actions", "settle-draft", "41", "--automation", "7", "--content-hash",
                         AutomationDraftColumnModel.contentHash(Self.proposedText), "--json"]],
                       "bound to the bytes this save wrote")
        XCTAssertNil(editor.proposals[7])
    }

    /// A linked draft whose text is the file's is confirmed, not saved: the
    /// confirm is the proposal's save, so it settles the proposal too.
    func testConfirmOfTheProposalsTextSettlesIt() async throws {
        let editor = makeEditor()
        let plan = try await openEdit(editor, link: sameTextLink, startText: AutomationEditFixtures.recipe)
        XCTAssertEqual(editor.drafts[7]?.buffer.isDirty, false)

        await editor.confirmShown(7, plan: plan, switching: .enable)

        XCTAssertEqual(editor.confirmations[7], .done)
        XCTAssertEqual(runner.calls("confirm").count, 1)
        XCTAssertEqual(runner.calls("settle-draft"),
                       [["actions", "settle-draft", "41", "--automation", "7", "--content-hash", "c-proposed",
                         "--json"]])
    }

    /// The file and the draft moved on to one other text during the press's
    /// flush: the approval on screen is not of it.
    func testConfirmOfAProposalReloadedDuringTheFlushIsCheckedAgain() async throws {
        let editor = makeEditor()
        let plan = try await openEdit(editor, link: sameTextLink, startText: AutomationEditFixtures.recipe)
        let form = try XCTUnwrap(editor.drafts[7])
        form.buffer.flushPending = {
            form.buffer.flushPending = nil
            form.buffer.reset(text: AutomationEditFixtures.recipe + "Pulled.\n", contentHash: "c-proposed")
        }

        await editor.confirmShown(7, plan: plan, switching: .enable)

        XCTAssertEqual(runner.calls("confirm"), [])
        XCTAssertEqual(runner.calls("settle-draft"), [])
        XCTAssertNil(editor.confirmations[7])
    }

    /// The same confirm over a file changed since the proposal: refused, no
    /// confirm, nothing settled.
    func testConfirmOfAStaleProposalIsRefused() async throws {
        let editor = makeEditor()
        let plan = try await openEdit(editor, link: sameTextLink, startText: AutomationEditFixtures.recipe)
        files[Self.editPath] = .regular(contentHash: "c-now")

        await editor.confirmShown(7, plan: plan, switching: .enable)

        XCTAssertEqual(editor.confirmations[7], .failed(AutomationEditorCenter.proposalChanged))
        XCTAssertEqual(runner.calls("confirm"), [])
        XCTAssertEqual(runner.calls("settle-draft"), [])
    }

    /// The index is behind the file (it holds A, the file holds B, the
    /// proposal replaces B with A): confirming would confirm the index's A
    /// while B stays on disk, so the draft is saved instead — guarded and
    /// settled like any save.
    func testConfirmOverAnIndexBehindTheFileSavesInstead() async throws {
        let editor = makeEditor()
        let plan = try await openEdit(editor, link: sameTextLink, loadedHash: "c-index",
                                      startText: AutomationEditFixtures.recipe)
        XCTAssertEqual(editor.drafts[7]?.buffer.isDirty, false)

        await editor.confirmShown(7, plan: plan, switching: .keep)

        XCTAssertEqual(runner.calls("confirm"), [], "the index's text is not confirmed")
        XCTAssertEqual(runner.calls("save").compactMap(expectedHash), ["c-proposed"])
        XCTAssertEqual(runner.calls("settle-draft").count, 1)
        XCTAssertEqual(editor.saving[7], .done)
    }

    /// Decided elsewhere first (an Approve on the phone, a Reject): the
    /// settle is a no-op; the save stands and the owner is told why their
    /// save did not decide the proposal.
    func testProposalDecidedElsewhereFirstTellsTheOwner() async throws {
        let editor = makeEditor()
        runner.on("settle-draft") { _ in
            Data(#"{"settled":false,"status":"rejected","reason":"it was already rejected"}"#.utf8)
        }
        let plan = try await openEdit(editor, link: editLink)

        let saved = await editor.commit(7, plan: plan, turnOn: false)

        XCTAssertEqual(saved, 7, "the save stands")
        XCTAssertEqual(editor.savedIDs[7], 7)
        XCTAssertEqual(editor.saving[7], .failed(AutomationEditorCenter.proposalNotDecided("it was already rejected")))
    }

    /// The save landed but the settle failed (database busy, row gone): the
    /// save stands, the panel says the proposal was not marked done, no crash.
    func testFailedSettleKeepsTheSave() async throws {
        let editor = makeEditor()
        runner.on("settle-draft") { _ in
            throw CLIRunnerError.nonZeroExit(code: 1, stderr: "no action #41")
        }
        let plan = try await openEdit(editor, link: editLink)

        let saved = await editor.commit(7, plan: plan, turnOn: false)

        XCTAssertEqual(saved, 7, "the save stands")
        XCTAssertEqual(editor.savedIDs[7], 7)
        XCTAssertEqual(editor.saving[7], .failed(AutomationEditorCenter.proposalNotSettled("no action #41")))
        XCTAssertFalse(AutomationEditorCenter.proposalNotSettled("x").contains("waits in the Inbox"),
                       "a row that is gone does not wait anywhere")
        XCTAssertNil(editor.drafts[7], "the draft was saved")
    }

    // MARK: - Linking

    /// The link is installed only when the draft holds the proposal's text:
    /// an open cut short (the owner navigated away before the panel adopted
    /// the text) or a plain Edit leaves the draft unlinked.
    func testLinkIsInstalledOnlyWithTheProposalsText() async throws {
        let editor = makeEditor()
        runner.on("show") { _ in try AutomationEditFixtures.showJSON(contentHash: "c-proposed") }
        XCTAssertTrue(editor.linkProposal(editLink, for: .existing(7, startText: Self.proposedText)))
        XCTAssertNil(editor.proposals[7], "nothing linked before the text is in the buffer")

        await editor.beginEdit(7, chatNewestText: nil)
        XCTAssertNil(editor.proposals[7], "a plain Edit is not the proposal's draft")
        await editor.beginEdit(7, chatNewestText: nil, startText: AutomationEditFixtures.recipe + "Other.\n")
        XCTAssertNil(editor.proposals[7], "another text is not the proposal's draft")

        await editor.beginEdit(7, chatNewestText: nil, startText: Self.proposedText)
        XCTAssertEqual(editor.proposals[7], editLink)
        XCTAssertEqual(editor.drafts[7]?.renderedText(), Self.proposedText)
    }

    /// After **Reload** the buffer is the file: the proposal opened again is
    /// adopted again (its text back in the buffer) before it is linked.
    func testProposalOpenedAgainAfterReloadIsAdoptedAgain() async throws {
        let editor = makeEditor()
        _ = try await openEdit(editor, link: editLink)
        await editor.reloadFromDisk(7)
        XCTAssertEqual(editor.drafts[7]?.renderedText(), AutomationEditFixtures.recipe)

        _ = try await openEdit(editor, link: editLink)

        XCTAssertEqual(editor.drafts[7]?.renderedText(), Self.proposedText)
        XCTAssertEqual(editor.proposals[7], editLink)
    }

    /// The draft held the proposal's text unchanged (nothing dirty) and the
    /// file changed meanwhile: opening the proposal again loads the new file
    /// and adopts the proposal's text again, never linking a draft that
    /// holds the new file's text.
    func testProposalOpenedAgainOverAChangedFileIsAdoptedAgain() async throws {
        let editor = makeEditor()
        _ = try await openEdit(editor, link: sameTextLink, startText: AutomationEditFixtures.recipe)
        let newer = AutomationEditFixtures.recipe + "Changed elsewhere.\n"

        _ = try await openEdit(editor, link: sameTextLink, loadedHash: "c-newer", loadedText: newer,
                               startText: AutomationEditFixtures.recipe)

        XCTAssertEqual(editor.drafts[7]?.renderedText(), AutomationEditFixtures.recipe)
        XCTAssertEqual(editor.proposals[7], sameTextLink)
    }

    /// A new draft takes the proposal linked to its context id when it begins.
    func testNewDraftTakesItsContextsProposal() async throws {
        let editor = makeEditor()
        let (key, _) = try await openNew(editor)
        XCTAssertEqual(editor.proposals[key], newLink)
        XCTAssertEqual(editor.pendingNewProposals, [:])
    }

    /// **Open Draft** while a save of that automation runs is refused, not
    /// silently opened unlinked.
    func testLinkIsRefusedWhileASaveRuns() async throws {
        let editor = makeEditor()
        let probes = Probes()
        let link = editLink
        runner.on("save") { args in
            await MainActor.run {
                probes.results.append(editor.saving[7] == .saving
                    && !editor.linkProposal(link, for: .existing(7, startText: link.recipeText)))
            }
            let path = Self.flag("--path", in: args) ?? ""
            return Data(#"{"automation_id":7,"path":"\#(path)","approval_hash":"h2","confirmed":true}"#.utf8)
        }
        let plan = try await openEdit(editor, link: nil)

        await editor.commit(7, plan: plan, turnOn: true)

        XCTAssertEqual(probes.results, [true], "reached the save, busy, and B's link refused there")
        XCTAssertNil(editor.pendingEditProposals[7])
        XCTAssertEqual(runner.calls("settle-draft"), [], "the running save was never the proposal's")
    }

    /// A confirm of proposal A in flight: opening proposal B for the same
    /// automation is refused, and A's confirm settles A — the link it
    /// captured before the wait — never B.
    func testLinkIsRefusedWhileAConfirmRunsAndTheConfirmSettlesItsOwnProposal() async throws {
        let editor = makeEditor()
        let probes = Probes()
        let other = SaveProposalLink(actionID: 99, path: Self.editPath, existingContentHash: "c-proposed",
                                     recipeText: AutomationEditFixtures.recipe)
        runner.on("confirm") { _ in
            await MainActor.run {
                probes.results.append(editor.confirmations[7] == .confirming
                    && !editor.linkProposal(other, for: .existing(7, startText: other.recipeText)))
            }
            return Data()
        }
        let plan = try await openEdit(editor, link: sameTextLink, startText: AutomationEditFixtures.recipe)

        await editor.confirmShown(7, plan: plan, switching: .keep)

        XCTAssertEqual(probes.results, [true], "reached the confirm, busy, and B's link refused there")
        XCTAssertEqual(editor.confirmations[7], .done)
        XCTAssertEqual(runner.calls("settle-draft").map { $0[2] }, ["41"], "A's confirm settles A")
    }

    /// An edit still in the page's debounce when Save is pressed is taken in
    /// by the flush — the page is not read-only then — and those bytes are
    /// checked again (AUTO-06), never the old bytes saved; the next press
    /// saves them.
    func testAnEditPendingAtThePressIsTakenInNotDropped() async throws {
        let editor = makeEditor()
        let probes = Probes()
        let plan = try await openEdit(editor, link: editLink)
        let buffer = try XCTUnwrap(editor.drafts[7]?.buffer)
        let edited = Self.proposedText + "Typed just before Save.\n"
        buffer.flushPending = {
            probes.results.append(editor.saving[7] != .saving && editor.confirmations[7] != .confirming)
            buffer.pageSent(text: edited, base: buffer.textRevision)
        }

        let first = await editor.commit(7, plan: plan, turnOn: true)

        XCTAssertFalse(probes.results.isEmpty, "the press flushed the page")
        XCTAssertEqual(probes.results.filter { !$0 }, [], "every flush ran while the page was still editable")
        XCTAssertNil(first, "checked again, not saved")
        XCTAssertEqual(runner.calls("save"), [], "the old bytes are never saved")
        XCTAssertEqual(runner.stdins("validate").last, edited, "the pending edit is what is checked")

        buffer.flushPending = nil
        guard case let .review(again) = editor.saving[7] else {
            return XCTFail("expected the edited bytes checked, got \(String(describing: editor.saving[7]))")
        }
        await editor.commit(7, plan: again, turnOn: true)
        XCTAssertEqual(runner.stdins("save"), [edited], "the saved bytes include the pending edit")
    }

    /// An unlinked press is reserved too: a proposal opened during its flush
    /// (Save or Confirm) is refused.
    func testAProposalOpenedDuringAnUnlinkedPressIsRefused() async throws {
        let editor = makeEditor()
        let probes = Probes()
        let link = editLink
        var plan = try await openEdit(editor, link: nil)
        editor.drafts[7]?.buffer.flushPending = {
            probes.results.append(!editor.linkProposal(link, for: .existing(7, startText: link.recipeText)))
        }
        await editor.commit(7, plan: plan, turnOn: true)
        XCTAssertEqual(probes.results, [true], "refused during an unlinked save's flush")

        setUpRunner()
        let confirming = makeEditor()
        plan = try await openEdit(confirming, link: nil, startText: AutomationEditFixtures.recipe)
        confirming.drafts[7]?.buffer.flushPending = {
            probes.results.append(!confirming.linkProposal(link, for: .existing(7, startText: link.recipeText)))
        }
        await confirming.confirmShown(7, plan: plan, switching: .keep)
        XCTAssertEqual(probes.results, [true, true], "refused during an unlinked confirm's flush")
        XCTAssertNil(confirming.pendingEditProposals[7])
    }

    /// A confirm saved instead keeps the press's switch intent:
    /// **Confirm Turned Off** disables first, **Confirm and Turn On** enables
    /// after the save.
    func testConfirmSavedInsteadFollowsTheSwitchIntent() async throws {
        for (switching, disables, enables) in [(AutomationEditorCenter.SwitchIntent.disable, 1, 0), (.enable, 0, 1)] {
            setUpRunner()
            let editor = makeEditor()
            let plan = try await openEdit(editor, link: sameTextLink, loadedHash: "c-index",
                                          startText: AutomationEditFixtures.recipe)

            await editor.confirmShown(7, plan: plan, switching: switching)

            XCTAssertEqual(runner.calls("save").count, 1, "\(switching)")
            XCTAssertEqual(runner.calls("disable").count, disables, "\(switching)")
            XCTAssertEqual(runner.calls("enable").count, enables, "\(switching)")
        }
    }

    /// The press is busy from its first line: a proposal B opened while the
    /// editor flushes the page's last keystroke (A's save) is refused.
    func testLinkIsRefusedDuringTheSavesFlush() async throws {
        let editor = makeEditor()
        let probes = Probes()
        let other = SaveProposalLink(actionID: 99, path: Self.editPath, existingContentHash: "c-proposed",
                                     recipeText: Self.proposedText)
        let plan = try await openEdit(editor, link: editLink)
        editor.drafts[7]?.buffer.flushPending = {
            probes.results.append(!editor.linkProposal(other, for: .existing(7, startText: other.recipeText)))
        }

        await editor.commit(7, plan: plan, turnOn: true)

        XCTAssertEqual(probes.results, [true], "the flush ran, and B's link was refused there")
        XCTAssertEqual(runner.calls("settle-draft").map { $0[2] }, ["41"])
    }

    /// The same for a confirm of A's unchanged text.
    func testLinkIsRefusedDuringTheConfirmsFlush() async throws {
        let editor = makeEditor()
        let probes = Probes()
        let other = SaveProposalLink(actionID: 99, path: Self.editPath, existingContentHash: "c-proposed",
                                     recipeText: AutomationEditFixtures.recipe)
        let plan = try await openEdit(editor, link: sameTextLink, startText: AutomationEditFixtures.recipe)
        editor.drafts[7]?.buffer.flushPending = {
            probes.results.append(!editor.linkProposal(other, for: .existing(7, startText: other.recipeText)))
        }

        await editor.confirmShown(7, plan: plan, switching: .keep)

        XCTAssertEqual(probes.results, [true], "the flush ran, and B's link was refused there")
        XCTAssertEqual(runner.calls("settle-draft").map { $0[2] }, ["41"])
    }

    /// The confirm stays busy until its settle is done: B cannot slip in
    /// between the confirm landing and the proposal settling.
    func testConfirmStaysBusyUntilItsSettleIsDone() async throws {
        let editor = makeEditor()
        let probes = Probes()
        let other = SaveProposalLink(actionID: 99, path: Self.editPath, existingContentHash: "c-proposed",
                                     recipeText: AutomationEditFixtures.recipe)
        runner.on("settle-draft") { _ in
            await MainActor.run {
                probes.results.append(editor.confirmations[7] == .confirming
                    && !editor.linkProposal(other, for: .existing(7, startText: other.recipeText)))
            }
            return Data(#"{"settled":true,"status":"applied","reason":""}"#.utf8)
        }
        let plan = try await openEdit(editor, link: sameTextLink, startText: AutomationEditFixtures.recipe)

        await editor.confirmShown(7, plan: plan, switching: .keep)

        XCTAssertEqual(probes.results, [true], "still confirming while the settle ran; B refused")
        XCTAssertEqual(editor.confirmations[7], .done, "published once the settle is done")
    }

    /// A plain Confirm on an enabled automation whose index lags the disk is
    /// saved instead — with the confirm's switch intent: never disabled,
    /// whether the save lands or fails.
    func testConfirmSavedInsteadNeverDisables() async throws {
        for saveFails in [false, true] {
            setUpRunner()
            let editor = makeEditor()
            if saveFails { runner.on("save") { _ in throw Self.changedOnDisk } }
            let plan = try await openEdit(editor, link: sameTextLink, loadedHash: "c-index",
                                          startText: AutomationEditFixtures.recipe)

            await editor.confirmShown(7, plan: plan, switching: .keep)

            XCTAssertEqual(runner.calls("save").count, 1, "saved instead (save fails: \(saveFails))")
            XCTAssertEqual(runner.calls("disable"), [], "never switched off (save fails: \(saveFails))")
            XCTAssertEqual(runner.calls("enable"), [], "and not switched on by a plain Confirm")
        }
    }

    // MARK: - Pending

    /// Opening the draft and discarding it (as quitting the app drops it)
    /// settles nothing; a later plain edit of the automation is no longer
    /// the proposal's.
    func testOpeningOrDiscardingSettlesNothing() async throws {
        let editor = makeEditor()
        _ = try await openEdit(editor, link: editLink)
        XCTAssertEqual(editor.proposals[7], editLink)

        editor.discard(7)

        XCTAssertNil(editor.proposals[7])
        let plan = try await openEdit(editor, link: nil)
        await editor.commit(7, plan: plan, turnOn: false)
        XCTAssertEqual(editor.saving[7], .done)
        XCTAssertEqual(runner.calls("settle-draft"), [])
    }

    /// **Reload** after the refusal: the draft is the file as it is now, no
    /// longer the proposal's.
    func testReloadDropsTheProposal() async throws {
        let editor = makeEditor()
        _ = try await openEdit(editor, link: editLink)

        await editor.reloadFromDisk(7)

        XCTAssertNil(editor.proposals[7])
    }
}
