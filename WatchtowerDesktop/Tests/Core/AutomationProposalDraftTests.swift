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

/// Open Draft on a `save_automation` proposal (owner decision, ask #1985):
/// the draft's save refuses a recipe changed since the proposal, and a
/// landed save settles the proposal (`actions settle-draft`); nothing else does.
@MainActor
final class AutomationProposalDraftTests: XCTestCase {
    private var runner: ProposalDraftRunner!

    private let editLink = SaveProposalLink(actionID: 41, path: "/acme/automations/digest.md",
                                            existingContentHash: "c-proposed")
    private let newLink = SaveProposalLink(actionID: 42, path: "/acme/automations/mail-digest.md",
                                           existingContentHash: nil)
    private static let changedOnDisk = CLIRunnerError.nonZeroExit(
        code: 1, stderr: "not saved: /acme/automations/digest.md changed on disk since you opened it")

    override func setUp() async throws {
        try await super.setUp()
        runner = ProposalDraftRunner()
        runner.on("validate") { _ in try AutomationEditFixtures.validateJSON(approval: "h2") }
        runner.on("save") { args in
            let path = Self.flag("--path", in: args) ?? ""
            return Data(#"{"automation_id":7,"path":"\#(path)","approval_hash":"h2","confirmed":true}"#.utf8)
        }
        runner.on("settle-draft") { _ in Data(#"{"settled":true,"status":"applied"}"#.utf8) }
    }

    /// An editor whose debounced checks never fire: the tests check by hand.
    private func makeEditor() -> AutomationEditorCenter {
        let sleep: (Duration) async -> Void = { _ in try? await Task.sleep(for: .seconds(3600)) }
        return AutomationEditorCenter(cli: AutomationsCLI(runner: runner), grants: { _ in [] },
                                      refresh: { _ in }, sleep: sleep)
    }

    /// Automation 7 opened from `link` with the file now hashing `fileHash`,
    /// the proposal's text adopted and checked.
    private func openEdit(
        _ editor: AutomationEditorCenter,
        link: SaveProposalLink?,
        fileHash: String = "c-proposed"
    ) async throws -> AutomationSavePlan {
        runner.on("show") { _ in try AutomationEditFixtures.showJSON(contentHash: fileHash) }
        let target = AutomationEditorTarget.existing(7, startText: AutomationEditFixtures.recipe + "One more line.\n")
        if let link { editor.linkProposal(link, for: target) }
        await editor.beginEdit(7, chatNewestText: nil, startText: AutomationEditFixtures.recipe + "One more line.\n")
        await editor.check(7)
        guard case let .review(plan) = editor.saving[7] else {
            XCTFail("expected a checked plan, got \(String(describing: editor.saving[7]))")
            throw CancellationError()
        }
        return plan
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

    /// The file changed after the proposal and before Open Draft (the
    /// editor loaded the new file): refused before anything runs — no
    /// disable, no save, no settle; the draft and the link stay.
    func testRecipeChangedBeforeOpeningIsRefusedUpFront() async throws {
        let editor = makeEditor()
        let plan = try await openEdit(editor, link: editLink, fileHash: "c-now")

        let saved = await editor.commit(7, plan: plan, turnOn: false)

        XCTAssertNil(saved)
        XCTAssertEqual(editor.saving[7], .failed(AutomationEditorCenter.proposalChanged))
        XCTAssertEqual(runner.calls("disable"), [], "the automation's switch is not touched")
        XCTAssertEqual(runner.calls("save"), [])
        XCTAssertEqual(runner.calls("settle-draft"), [], "a refused save settles nothing")
        XCTAssertNotNil(editor.drafts[7], "the owner's draft is kept")
        XCTAssertEqual(editor.proposals[7], editLink, "still the proposal's draft: the row stays pending")
    }

    /// The file changed while the draft was open: the save expects the
    /// proposal's hash, Go refuses it (`save --expect-content-hash`: the
    /// file is not written) and the proposal's sentence is shown.
    func testRecipeChangedWhileOpenIsRefused() async throws {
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
    /// proposal's sentence (not "pick another name"), nothing settled. The
    /// save goes to the proposal's own file, expected absent.
    func testNewRecipeWhoseFileNowExistsIsRefused() async throws {
        let editor = makeEditor()
        runner.on("save") { _ in throw Self.changedOnDisk }
        let key = AutomationEditorCenter.newDraftKey(conversationID: 9)
        editor.linkProposal(newLink, for: .newDraft(contextID: "draft-p", scope: .personal, startText: nil))
        editor.claimPendingProposal(contextID: "draft-p", key: key)
        editor.beginNew(key: key, scope: .personal, recipeDir: "/acme/automations",
                        startText: AutomationEditFixtures.recipe)
        await editor.check(key)
        guard case let .review(plan) = editor.saving[key] else {
            return XCTFail("expected a checked plan, got \(String(describing: editor.saving[key]))")
        }

        await editor.commit(key, plan: plan, turnOn: false)

        XCTAssertEqual(editor.saving[key], .failed(AutomationEditorCenter.proposalChanged))
        let call = try XCTUnwrap(runner.calls("save").first)
        XCTAssertEqual(Self.flag("--path", in: call), "/acme/automations/mail-digest.md",
                       "the proposal's file, whatever the draft's name")
        XCTAssertEqual(expectedHash(of: call), "", "a new recipe's file must not exist")
        XCTAssertEqual(runner.calls("settle-draft"), [])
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
                       [["actions", "settle-draft", "41", "--automation", "7", "--json"]])
        XCTAssertNil(editor.proposals[7])
    }

    /// Decided elsewhere first (an Approve on the phone, a Reject): the
    /// settle is a no-op Go reports; the save stands and nothing fails.
    func testProposalDecidedElsewhereFirstStillSaves() async throws {
        let editor = makeEditor()
        runner.on("settle-draft") { _ in Data(#"{"settled":false,"status":"rejected"}"#.utf8) }
        let plan = try await openEdit(editor, link: editLink)

        let saved = await editor.commit(7, plan: plan, turnOn: false)

        XCTAssertEqual(saved, 7)
        XCTAssertEqual(editor.saving[7], .done)
        XCTAssertEqual(runner.calls("settle-draft").count, 1)
    }

    /// The save landed but the settle failed (database busy, row gone): the
    /// save stands, the panel says the proposal still waits, no crash.
    func testFailedSettleKeepsTheSaveAndSaysTheProposalWaits() async throws {
        let editor = makeEditor()
        runner.on("settle-draft") { _ in
            throw CLIRunnerError.nonZeroExit(code: 1, stderr: "database is locked")
        }
        let plan = try await openEdit(editor, link: editLink)

        let saved = await editor.commit(7, plan: plan, turnOn: false)

        XCTAssertEqual(saved, 7, "the save stands")
        XCTAssertEqual(editor.savedIDs[7], 7)
        XCTAssertEqual(editor.saving[7], .failed(AutomationEditorCenter.proposalNotSettled("database is locked")))
        XCTAssertNil(editor.drafts[7], "the draft was saved")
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
        XCTAssertEqual(runner.calls("save").compactMap(expectedHash), ["c-proposed"],
                       "a plain edit expects the file it loaded")
        XCTAssertEqual(runner.calls("settle-draft"), [])
    }

    /// **Reload** after the refusal: the draft is the file as it is now, no
    /// longer the proposal's.
    func testReloadDropsTheProposal() async throws {
        let editor = makeEditor()
        _ = try await openEdit(editor, link: editLink, fileHash: "c-now")

        await editor.reloadFromDisk(7)

        XCTAssertNil(editor.proposals[7])
    }
}
