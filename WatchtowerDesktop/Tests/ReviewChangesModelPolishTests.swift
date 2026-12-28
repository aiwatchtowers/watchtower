import GRDB
import WatchtowerCore
import XCTest
@testable import WatchtowerDesktop

/// Review polish (#958): Full file per file, the chapter risk list, a refused
/// Approve, Deep's chapter Viewed (Chapter
/// viewed → and the chapter list toggle). Split out of ReviewChangesModelTests
/// to keep that file under the length cap.
extension ReviewChangesModelTests {
    /// Full file is per file view (board #959): another file opens on Changes.
    func testSelectingAnotherFileResetsFullFile() async throws {
        let h = try harness()
        h.baseScript(paths: ["a.go", "b.go"])
        h.cli.script("file", [fileJSON(old: "a\n", new: "a2\n"), fileJSON(old: "b\n", new: "b2\n")])
        await h.model.open()
        await h.model.select("a.go")
        h.model.fullFile = true
        await h.model.select("a.go")
        XCTAssertTrue(h.model.fullFile, "re-selecting the same file keeps Full file")
        await h.model.select("b.go")
        XCTAssertFalse(h.model.fullFile)
    }

    private func openThreeChapters(_ h: ReviewModelHarness) async -> [String] {
        await openDeep(h, paths: ["cmd/a.go", "cmd/b.go", "lib/c.go", "pkg/d.go"])
        return h.model.chapters.map(\.key)
    }

    func testMarkChapterViewedMarksEveryFileAndMovesOn() async throws {
        let h = try harness()
        let keys = await openThreeChapters(h)
        XCTAssertEqual(keys.count, 3)
        XCTAssertEqual(h.model.currentChapterKey, keys[0])
        let first = try XCTUnwrap(h.model.chapters.first)
        try await h.model.toggleViewed(first.paths[0])
        try await h.model.markChapterViewed(keys[0])
        for path in first.paths { XCTAssertTrue(h.model.isViewed(path)) }
        XCTAssertEqual(h.model.currentChapterKey, keys[1])
        XCTAssertFalse(h.model.isViewed(h.model.chapters[1].paths[0]))
    }

    func testMarkChapterViewedSkipsDoneChaptersAndWraps() async throws {
        let h = try harness()
        let keys = await openThreeChapters(h)
        try await h.model.setViewed(h.model.chapters[1].paths, on: true)
        try await h.model.markChapterViewed(keys[0])
        XCTAssertEqual(h.model.currentChapterKey, keys[2], "the done middle chapter is skipped")
        try await h.model.markChapterViewed(keys[2])
        XCTAssertEqual(h.model.phase, .wrapup, "nothing undone is left")
        try await h.model.toggleChapterViewed(keys[1])
        XCTAssertEqual(h.model.nextUndoneChapter(after: keys[2]), keys[1])
        XCTAssertEqual(h.model.nextUndoneChapter(after: keys[1]), nil, "the only undone chapter is the asked one")
    }

    func testMarkLastChapterGoesToWrapUp() async throws {
        let h = try harness()
        let keys = await openThreeChapters(h)
        try await h.model.setViewed(h.model.chapters[0].paths + h.model.chapters[1].paths, on: true)
        try await h.model.selectChapter(keys[2])
        try await h.model.markChapterViewed(keys[2])
        XCTAssertEqual(h.model.phase, .wrapup)
    }

    func testToggleChapterViewedOnDoneChapterUnviewsAllAndStays() async throws {
        let h = try harness()
        let keys = await openThreeChapters(h)
        try await h.model.markChapterViewed(keys[0])
        XCTAssertEqual(h.model.currentChapterKey, keys[1])
        try await h.model.toggleChapterViewed(keys[0])
        for path in h.model.chapters[0].paths { XCTAssertFalse(h.model.isViewed(path)) }
        XCTAssertEqual(h.model.currentChapterKey, keys[1], "un-viewing does not move")
        try await h.model.toggleChapterViewed(keys[0])
        XCTAssertTrue(h.model.chapters[0].paths.allSatisfy { h.model.isViewed($0) })
    }

    func testChangedFileUnmarksTheChapter() async throws {
        let h = try harness()
        h.cli.script("start", [deepStartJSON(), deepStartJSON(tree: "u")])
        h.cli.script("context", [deepContextJSON()])
        h.cli.script("diff", [diffJSON(["cmd/x.go", "pkg/y.go"]), diffJSON(["cmd/x.go", "pkg/y.go"], hunk: "changed")])
        await h.model.open()
        await h.settle()
        try await h.model.markChapterViewed("dir:cmd")
        let chapter = try XCTUnwrap(h.model.chapters.first { $0.key == "dir:cmd" })
        XCTAssertTrue(ReviewChapters.done(chapter) { h.model.isViewed($0) })
        await h.model.refresh()
        let after = try XCTUnwrap(h.model.chapters.first { $0.key == "dir:cmd" })
        XCTAssertFalse(ReviewChapters.done(after) { h.model.isViewed($0) })
    }

    func testSetViewedWithAnUnknownPathWritesNothing() async throws {
        let h = try harness()
        _ = await openThreeChapters(h)
        await assertThrowsAsync { try await h.model.setViewed(["cmd/a.go", "nope.go"], on: true) }
        XCTAssertFalse(h.model.isViewed("cmd/a.go"))
    }

    /// Go refuses because the round was approved elsewhere (another window,
    /// a CLI): the model shows the stored approved outcome and "already sent".
    func testApproveRefusedOnARoundApprovedElsewhereShowsItsOutcome() async throws {
        let h = try harness()
        h.baseScript()
        h.cli.script(["approve": #"{"ok":true,"sent":false}"#])
        await h.model.open()
        try await h.db.write { try $0.execute(sql: "UPDATE review_rounds SET status = 'sent', outcome = 'approved' WHERE id = 7") }
        await h.model.approve(resolveOpen: false)
        XCTAssertTrue(h.sink.lines.isEmpty)
        XCTAssertNil(h.model.approvedAt, "this window did not approve it")
        XCTAssertEqual(h.model.lastError, ReviewChangesModel.alreadySentMessage)
        XCTAssertEqual(h.model.round?.status, "sent")
        XCTAssertEqual(h.model.round?.outcome, "approved")
    }

    /// The chapter section shows a ready overview's risks as current, and a
    /// failed refresh keeps the last ready overview's risks, out of date.
    func testChapterRiskListMarksAFailedRefreshOutOfDate() async throws {
        let h = try harness()
        h.cli.script("overview", [overviewJSON(), #"{"ok":false,"error":"the overview model timed out"}"#])
        await openDeep(h)
        await awaitOverview(h)
        let ready = try XCTUnwrap(h.model.chapterRiskList("dir:pkg"))
        XCTAssertEqual(ready.risks.map(\.why), ["locks"])
        XCTAssertFalse(ready.outOfDate)
        h.model.makeOverview()
        await awaitOverview(h)
        XCTAssertEqual(h.model.overview, .failed("the overview model timed out"))
        let failed = try XCTUnwrap(h.model.chapterRiskList("dir:pkg"))
        XCTAssertEqual(failed.risks.map(\.why), ["locks"])
        XCTAssertTrue(failed.outOfDate)
    }

    /// No overview at all: nothing to list (the section offers to run one).
    func testChapterRiskListIsNilWithoutAnOverview() async throws {
        let h = try harness()
        h.cli.script(["overview": #"{"ok":false,"error":"database is locked"}"#])
        await openDeep(h)
        await awaitOverview(h)
        XCTAssertNil(h.model.chapterRiskList("dir:pkg"))
    }

    /// P29 / codex 4 (#3436 fix round 1): a held round line whose later try
    /// ends `unknown` shows that outcome, not the held one.
    func testAHeldRoundLineShowsItsRetrysOutcome() async throws {
        let h = try harness()
        h.baseScript()
        h.cli.script(["send": #"{"ok":true,"sent":true,"comments":1,"line":"review 7"}"#])
        h.sink.result = .held
        await h.model.open()
        try await h.db.write { db in
            _ = try ReviewQueries.addDraft(db, roundID: 7, path: "a.go", side: "new", startLine: 1, endLine: 1,
                                           anchor: CommentAnchor(quote: "x", prefix: "", suffix: "", heading: ""), treeSHA: "t7", body: "x")
        }
        await h.model.send()
        XCTAssertEqual(h.model.lastSend, .held)
        let retry = try XCTUnwrap(h.sink.onRetry)
        retry(.unknown)
        XCTAssertEqual(h.model.lastSend, .unknown)
    }

    /// PROJ-12 (#3033): the toolbar and the approved banner ask for no Return
    /// once the owner pressed his own, and say to look first while a call is open.
    func testARoundLinesTextAfterItsHeldReturnEnded() async throws {
        let h = try harness()
        h.baseScript()
        h.cli.script(["send": #"{"ok":true,"sent":true,"comments":1,"line":"review 7"}"#])
        h.sink.result = .returnHeld
        await h.model.open()
        try await h.db.write { db in
            _ = try ReviewQueries.addDraft(db, roundID: 7, path: "a.go", side: "new", startLine: 1, endLine: 1,
                                           anchor: CommentAnchor(quote: "x", prefix: "", suffix: "", heading: ""), treeSHA: "t7", body: "x")
        }
        await h.model.send()
        let retry = try XCTUnwrap(h.sink.onRetry)
        retry(.typed)
        h.sink.look = WorkchatOutgoing.lookFirstToolOpen
        XCTAssertEqual(ReviewToolbar.deliveryText(h.model.lastSend, lookFirst: h.model.lineLookFirst),
                       "Line pasted, not sent. \(WorkchatOutgoing.lookFirstToolOpen)")
        XCTAssertEqual(ReviewApprovePresentation.delivery(h.model.lastSend, lookFirst: h.model.lineLookFirst).text,
                       "line pasted, not sent. \(WorkchatOutgoing.lookFirstToolOpen)")
        h.sink.look = nil
        XCTAssertEqual(ReviewToolbar.deliveryText(h.model.lastSend, lookFirst: h.model.lineLookFirst),
                       "Line pasted — press Return in the terminal")
        retry(.unknown) // the owner's own Return, or an end nobody saw
        XCTAssertEqual(ReviewToolbar.deliveryText(h.model.lastSend, lookFirst: h.model.lineLookFirst),
                       SessionLineDelivery.reviewUnknownNote)
        XCTAssertFalse(ReviewApprovePresentation.delivery(h.model.lastSend).reached)
    }
}
