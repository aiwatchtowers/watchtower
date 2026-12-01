import XCTest
@testable import WatchtowerCore

/// A CLI double answering by subcommand (`args[1]`) and recording every call.
private final class ProposalDraftRunner: CLIRunnerProtocol, @unchecked Sendable {
    typealias Handler = @Sendable ([String]) throws -> Data

    private let lock = NSLock()
    private var handlers: [String: Handler] = [:]
    private var log: [[String]] = []

    func on(_ subcommand: String, _ handler: @escaping Handler) {
        lock.withLock { handlers[subcommand] = handler }
    }

    func calls(_ subcommand: String) -> [[String]] {
        lock.withLock { log.filter { $0.count > 1 && $0[1] == subcommand } }
    }

    func run(args: [String]) async throws -> Data {
        let sub = args.count > 1 ? args[1] : ""
        let handler = lock.withLock {
            log.append(args)
            return handlers[sub]
        }
        return try handler?(args) ?? Data()
    }

    func run(args: [String], stdin _: Data) async throws -> Data {
        try await run(args: args)
    }
}

/// The recipe files as the editor reads them before a proposal's save: a
/// content hash per path, none for a missing file.
private final class FakeRecipeFiles: @unchecked Sendable {
    private let lock = NSLock()
    private var hashes: [String: String] = [:]

    subscript(path: String) -> String? {
        get { lock.withLock { hashes[path] } }
        set { lock.withLock { hashes[path] = newValue } }
    }

    func hash(_ path: String) -> String? { self[path] }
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
        runner = ProposalDraftRunner()
        files = FakeRecipeFiles()
        files[Self.editPath] = "c-proposed"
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
                                      refresh: { _ in }, sleep: sleep, fileContentHash: files.hash)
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
        files[Self.editPath] = "c-now"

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
        files[newLink.path] = "c-someone-elses"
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

        await editor.confirmShown(7, plan: plan, turnOn: true)

        XCTAssertEqual(editor.confirmations[7], .done)
        XCTAssertEqual(runner.calls("confirm").count, 1)
        XCTAssertEqual(runner.calls("settle-draft"),
                       [["actions", "settle-draft", "41", "--automation", "7", "--content-hash", "c-proposed",
                         "--json"]])
    }

    /// The same confirm over a file changed since the proposal: refused, no
    /// confirm, nothing settled.
    func testConfirmOfAStaleProposalIsRefused() async throws {
        let editor = makeEditor()
        let plan = try await openEdit(editor, link: sameTextLink, startText: AutomationEditFixtures.recipe)
        files[Self.editPath] = "c-now"

        await editor.confirmShown(7, plan: plan, turnOn: true)

        XCTAssertEqual(editor.confirmations[7], .failed(AutomationEditorCenter.proposalChanged))
        XCTAssertEqual(runner.calls("confirm"), [])
        XCTAssertEqual(runner.calls("settle-draft"), [])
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
        let gate = DispatchSemaphore(value: 0)
        runner.on("save") { args in
            gate.wait()
            let path = Self.flag("--path", in: args) ?? ""
            return Data(#"{"automation_id":7,"path":"\#(path)","approval_hash":"h2","confirmed":true}"#.utf8)
        }
        let plan = try await openEdit(editor, link: nil)
        let save = Task { await editor.commit(7, plan: plan, turnOn: true) }
        for _ in 0..<10_000 where editor.saving[7] != .saving { await Task.yield() }
        XCTAssertEqual(editor.saving[7], .saving)

        XCTAssertFalse(editor.linkProposal(editLink, for: .existing(7, startText: Self.proposedText)))
        XCTAssertNil(editor.pendingEditProposals[7])

        gate.signal()
        _ = await save.value
        XCTAssertEqual(runner.calls("settle-draft"), [], "the running save was never the proposal's")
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
