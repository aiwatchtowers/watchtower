import XCTest
@testable import WatchtowerCore
import WatchtowerTestSupport

/// The reviewer beside Branch review (board #1025, tech spec §6): the thread
/// key, the main tool-mode spec that reads the round's folder, and the compact
/// per-turn branch map.
@MainActor
final class ReviewerSurfaceTests: XCTestCase {
    private func round(branch: String = "", source: String = "session") throws -> ReviewRoundInfo {
        let json = """
        {"id":3,"status":"open","mode":"deep","folderRoot":"/tmp/acme-wt","baseSha":"b","baseLabel":"origin/main",
         "treeSha":"t3","prevRoundId":0,"prevTreeSha":"","prevTreeLost":false,"source":"\(source)","branch":"\(branch)"}
        """
        return try JSONDecoder().decode(ReviewRoundInfo.self, from: Data(json.utf8))
    }

    // MARK: - Reader

    /// How the reviewer reads the folder comes from the provider's catalog
    /// row (LLMTRANSPORT-01), never from its name; an unread catalog reads nothing.
    func testReaderComesFromTheReadFolderCapability() {
        XCTAssertEqual(ReviewerSurface.Reader(ProviderCapabilities(readFolder: "tools")), .claudeTools)
        XCTAssertEqual(ReviewerSurface.Reader(ProviderCapabilities(readFolder: "shell_sandbox")), .codexSandbox)
        XCTAssertEqual(ReviewerSurface.Reader(ProviderCapabilities(readFolder: "folder_tools")), .folderTools)
        XCTAssertEqual(ReviewerSurface.Reader(ProviderCapabilities(readFolder: "none")), .none)
        XCTAssertEqual(ReviewerSurface.Reader(.none), .none)
    }

    // MARK: - Reviewed folder (#2003)

    /// A folder round in a bench folder other than home has no branch of its
    /// own: its thread keys by that folder's branch, never home's — and
    /// stays closed until that folder's status is read.
    func testAnotherFoldersRoundNeverKeysByHomesBranch() throws {
        let home = WorkbenchGitStatus(branch: "main")
        let hub = WorkbenchGitStatus(branch: "feature/hub")
        XCTAssertEqual(ReviewerSurface.folderStatus(.home, homeStatus: home), home)
        XCTAssertEqual(ReviewerSurface.folderStatus(.other(hub), homeStatus: home), hub)
        XCTAssertNil(ReviewerSurface.folderStatus(.other(nil), homeStatus: home), "an unread folder never borrows home's")
        XCTAssertNil(ReviewerSurface.folderStatus(nil, homeStatus: home), "an unknown folder never borrows home's")

        let folderRound = try round()
        let inHub = try XCTUnwrap(ReviewerSurface.context(
            projectID: 4, sessionID: 9, folderID: 5, round: folderRound, place: .main,
            mainStatus: ReviewerSurface.folderStatus(.other(hub), homeStatus: home)))
        XCTAssertEqual(inHub.branch, "feature/hub")
        XCTAssertEqual(inHub.folderID, 5)
        XCTAssertNil(ReviewerSurface.context(
            projectID: 4, sessionID: 9, folderID: 5, round: folderRound, place: .main,
            mainStatus: ReviewerSurface.folderStatus(.other(nil), homeStatus: home)))
    }

    // MARK: - Thread key

    func testThreadKeyIsTheRoundBranchWhenSet() throws {
        let folder = WorkbenchGitStatus(branch: "main")
        let key = ReviewerSurface.threadBranch(round: try round(branch: "feature/tip", source: "pr"),
                                               folderStatus: folder, sessionID: 9)
        XCTAssertEqual(key, "feature/tip", "a branch-tip round names its branch, whatever the folder is on")
    }

    func testThreadKeyFallsBackToTheFoldersBranch() throws {
        let folder = WorkbenchGitStatus(branch: "feature/registry")
        XCTAssertEqual(ReviewerSurface.threadBranch(round: try round(), folderStatus: folder, sessionID: 9), "feature/registry")
        XCTAssertEqual(ReviewerSurface.threadBranch(round: nil, folderStatus: folder, sessionID: 9), "feature/registry")
    }

    func testTwoSessionsOnOneBranchShareTheKey() throws {
        let folder = WorkbenchGitStatus(branch: "feature/registry")
        let first = ReviewerSurface.threadBranch(round: try round(), folderStatus: folder, sessionID: 1)
        let second = ReviewerSurface.threadBranch(round: try round(), folderStatus: folder, sessionID: 2)
        XCTAssertEqual(first, second)
        XCTAssertEqual(ReviewerSurface.contextID(projectID: 4, branch: try XCTUnwrap(first)), "4:feature/registry")
    }

    func testDetachedHeadKeysByTheSession() throws {
        let detached = WorkbenchGitStatus(branch: "", detached: true, head: "abc1234")
        XCTAssertEqual(ReviewerSurface.threadBranch(round: try round(), folderStatus: detached, sessionID: 9), "session:9")
        let noBranch = WorkbenchGitStatus(git: false)
        XCTAssertEqual(ReviewerSurface.threadBranch(round: nil, folderStatus: noBranch, sessionID: 9), "session:9")
    }

    func testNoKeyWhileTheFoldersStatusIsUnknown() throws {
        XCTAssertNil(ReviewerSurface.threadBranch(round: try round(), folderStatus: nil, sessionID: 9))
    }

    // MARK: - Spec

    private let context = ReviewerSurface.Context(
        projectID: 4, branch: "feature/registry", branchLabel: "feature/registry",
        roundID: 7, inWorktree: true
    )

    func testSpecIsMainToolModeAndReadsTheRoundsFolder() {
        ProviderCatalogFixture.seedShared()
        let spec = ReviewerSurface.spec(context: context, conversationID: 11, reader: { .claudeTools }, map: { .empty })
        XCTAssertEqual(spec.toolAccess, .actions(surface: "main"), "the main chat's tools (spec 2026-12-03 §1, D2)")
        let options = spec.runOptions()
        XCTAssertEqual(spec.turnToolMode(turnID: "t", options: options, provider: "claude"),
                       ChatToolMode(surface: "main", conversationID: 11, turnID: "t", contextType: "review_reviewer",
                                    contextID: "4:feature/registry"))
        XCTAssertNil(spec.turnToolMode(turnID: "t", options: options, provider: "codex"),
                     "codex reads the round's folder with no tool mode (P2)")
        XCTAssertEqual(spec.persistence, .database(conversationID: 11))
        XCTAssertTrue(spec.feedDrawsActionCards, "the panel draws its approval cards (#2595 carryover 1)")
        XCTAssertEqual(spec.key, EmbeddedChatKey(contextType: "review_reviewer", contextID: "4:feature/registry", conversationID: 11))
        XCTAssertEqual(spec.runOptions(), ChatRunOptions(purpose: "review.reviewer", readFolderRoundID: 7),
                       "the CLI reads the round's folder; never --read-folder (owner, ask #611)")
        XCTAssertTrue(spec.ownerInstructions)
    }

    func testAProviderThatCannotReadRunsWithoutTheFolder() {
        let spec = ReviewerSurface.spec(context: context, conversationID: 11, reader: { .none }, map: { .empty })
        XCTAssertNil(spec.runOptions().readFolder)
        XCTAssertNil(spec.runOptions().readFolderRoundID)
        XCTAssertTrue(spec.systemPrompt().contains("You cannot read any file"))
    }

    func testSystemPromptSaysItIsNotTheAuthor() {
        let prompt = ReviewerSurface.systemPrompt(context: context, reader: .codexSandbox)
        XCTAssertTrue(prompt.contains("\"feature/registry\""))
        XCTAssertTrue(prompt.contains("never talk to it"))
        XCTAssertTrue(prompt.contains("read-only sandbox"))
    }

    /// Each turn carries the map as it is when the turn starts: the chapter
    /// open on screen then.
    func testEachTurnCarriesTheMapOfThatMoment() {
        var open = "dir:a"
        let chapters: [ReviewerMapInput.Chapter] = [
            .init(key: "dir:a", title: "Capability table", level: "breaking", paths: ["a/caps.go"]),
            .init(key: "dir:b", title: "Fallback chain", level: "", paths: ["b/fallback.go"])
        ]
        let input = {
            ReviewerMapInput(chapters: chapters, summary: "Moves capabilities into a table.", openChapterKey: open)
        }
        let spec = ReviewerSurface.spec(context: context, conversationID: 11, reader: { .claudeTools }, map: { input() })
        let turn = { spec.turnPrompt(ChatTurnInput(text: "What breaks?", previousOwnerMessageAt: nil, turnID: "t")) }
        XCTAssertTrue(turn().contains("Open on the owner's screen: Capability table (dir:a)"))
        XCTAssertTrue(turn().hasSuffix("=== THE OWNER'S QUESTION ===\nWhat breaks?"))
        open = "dir:b"
        XCTAssertTrue(turn().contains("Open on the owner's screen: Fallback chain (dir:b)"))
    }

    func testMapLine() {
        XCTAssertEqual(ReviewerSurface.mapLine(context, reader: .claudeTools),
                       "Read-only · reads feature/registry in the session's worktree · sees the chapters, their danger"
                       + " and the summary · never talks to the author's session")
        let folder = ReviewerSurface.Context(projectID: 4, branch: "session:9", branchLabel: "", roundID: 7,
                                             inWorktree: false)
        XCTAssertTrue(ReviewerSurface.mapLine(folder, reader: .codexSandbox)
            .hasPrefix("Read-only · reads this branch in the workbench folder"))
        XCTAssertTrue(ReviewerSurface.mapLine(context, reader: .none)
            .hasPrefix("Read-only · answers from the branch map only — this AI provider cannot read files"))
    }

    /// A branch-tip round's folder is on another branch: the line and the
    /// prompt say so instead of claiming the branch is read.
    func testBranchTipRoundSaysTheFolderIsNotTheBranch() {
        let tip = ReviewerSurface.Context(projectID: 4, branch: "feature/x", branchLabel: "feature/x", roundID: 7,
                                          inWorktree: false, tipTree: "abc123")
        XCTAssertTrue(ReviewerSurface.mapLine(tip, reader: .claudeTools)
            .hasPrefix("Read-only · reads the workbench folder, which is not on feature/x"))
        let codex = ReviewerSurface.systemPrompt(context: tip, reader: .codexSandbox)
        XCTAssertTrue(codex.contains("checked out on another branch, not on \"feature/x\""))
        XCTAssertTrue(codex.contains("git show abc123:<path>"))
        XCTAssertTrue(ReviewerSurface.systemPrompt(context: tip, reader: .claudeTools).contains("checked out on another branch"))
        XCTAssertFalse(ReviewerSurface.systemPrompt(context: tip, reader: .none).contains("checked out on another branch"))
        XCTAssertFalse(ReviewerSurface.systemPrompt(context: context, reader: .codexSandbox).contains("checked out on another branch"))
    }

    /// Each `read_folder` value names its own way of reading and no other's.
    func testSystemPromptNamesOnlyTheRowsOwnTools() {
        let markers = ["tools": "Read, Grep, Glob and LS", "shell_sandbox": "read-only sandbox",
                       "folder_tools": "folder_list, folder_search and folder_read",
                       "none": "You cannot read any file"]
        for value in markers.keys {
            let reader = ReviewerSurface.Reader(ProviderCapabilities(readFolder: value))
            let prompt = ReviewerSurface.systemPrompt(context: context, reader: reader)
            for (other, marker) in markers {
                XCTAssertEqual(prompt.contains(marker), other == value, "\(value): \(marker)")
            }
        }
    }

    func testFolderToolsReaderReadsTheRoundsFolderWithoutToolMode() {
        ProviderCatalogFixture.seedShared()
        let reader = ReviewerSurface.Reader(AIModelCatalog.shared.capabilities(for: "opencode"))
        let spec = ReviewerSurface.spec(context: context, conversationID: 11, reader: { reader }, map: { .empty })
        let options = spec.runOptions()
        XCTAssertEqual(options.readFolderRoundID, 7)
        XCTAssertNil(spec.turnToolMode(turnID: "t", options: options, provider: "opencode"))
        let prompt = spec.systemPrompt()
        XCTAssertTrue(prompt.contains("paths are relative to the folder"))
        XCTAssertFalse(prompt.contains("Grep"))
        XCTAssertTrue(ReviewerSurface.mapLine(context, reader: reader).contains("reads feature/registry"))

        let tip = ReviewerSurface.Context(projectID: 4, branch: "feature/x", branchLabel: "feature/x", roundID: 7,
                                          inWorktree: false, tipTree: "abc123")
        let tipPrompt = ReviewerSurface.systemPrompt(context: tip, reader: reader)
        XCTAssertTrue(tipPrompt.contains("Say so when an answer rests on a file the branch changes."))
        XCTAssertFalse(tipPrompt.contains("git show"), "the folder tools run no git")
    }

    // MARK: - Brief

    func testBriefListsDangerSummaryAndCountsTheSkippable() {
        let brief = ReviewerMapBrief.render(ReviewerMapInput(chapters: [
            .init(key: "lane:tn/g7", title: "Provider capability table", level: "breaking",
                  paths: ["internal/providers/capabilities.go", "internal/providers/registry.go"]),
            .init(key: "dir:internal/auth", title: "Token store", level: "significant",
                  paths: ["a.go", "b.go", "c.go", "d.go"]),
            .init(key: "collapsed", title: "Can skip", level: "", paths: ["go.sum", "gen.pb.go"])
        ], summary: "Providers come from a table.", openChapterKey: nil))
        XCTAssertTrue(brief.contains("3 chapters, 8 files"))
        XCTAssertTrue(brief.contains("Summary: Providers come from a table."))
        XCTAssertTrue(brief.contains(
            "- [breaking] Provider capability table (lane:tn/g7) — 2 files: internal/providers/capabilities.go, internal/providers/registry.go"))
        XCTAssertTrue(brief.contains("- [significant] Token store (dir:internal/auth) — 4 files: a.go, b.go, c.go (+1 more)"))
        XCTAssertTrue(brief.contains("- Can skip (generated, lock and vendored files): 2 files"))
        XCTAssertFalse(brief.contains("go.sum"), "the skippable files are counted, not listed")
        XCTAssertFalse(brief.contains("Open on the owner's screen"))
    }

    func testBriefWithoutASummarySaysSo() {
        XCTAssertTrue(ReviewerMapBrief.render(.empty).contains("Summary: none yet."))
    }

    /// A 700-file branch in 140 chapters with long titles and a long summary:
    /// the brief stays under its cap, keeps the most dangerous chapters (they
    /// come first) and counts the rest.
    func testBriefStaysUnderItsCapOnA700FileMap() {
        var chapters: [ReviewerMapInput.Chapter] = []
        for n in 0..<140 {
            let paths = (0..<5).map { "internal/package\(n)/subsystem/with/a/long/path/file\($0)_implementation.go" }
            chapters.append(.init(key: "dir:internal/package\(n)", title: String(repeating: "Chapter \(n) ", count: 20),
                                  level: n < 10 ? "breaking" : "normal", paths: paths))
        }
        let input = ReviewerMapInput(chapters: chapters, summary: String(repeating: "A long summary. ", count: 400),
                                     openChapterKey: "dir:internal/package3")
        let brief = ReviewerMapBrief.render(input)
        XCTAssertEqual(Set(chapters.flatMap(\.paths)).count, 700)
        XCTAssertLessThanOrEqual(brief.count, ReviewerMapBrief.maxCharacters)
        XCTAssertTrue(brief.contains("(dir:internal/package0)"), "the first (most dangerous) chapter is kept")
        XCTAssertTrue(brief.contains("Open on the owner's screen:"))
        XCTAssertTrue(brief.contains("more chapters not listed"))
    }
}
