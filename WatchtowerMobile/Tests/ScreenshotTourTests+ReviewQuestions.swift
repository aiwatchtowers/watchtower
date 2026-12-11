import SwiftUI
import WatchtowerKit
import XCTest
@testable import WatchtowerMobile

/// Board #1260's frames of the tour (spec 2026-12-11 §5.3, mockups P1/P2): a review with questions the hub marks
/// verdict-optional, open on its first question with Next question in the bar, open with every question answered, and
/// the same review closed without a verdict.
extension ScreenshotTourTests {
    /// `SHOTS_ONLY=review-questions` runs `testTheReviewQuestionsShots` alone.
    static let onlyReviewQuestions = ProcessInfo.processInfo.environment["WATCHTOWER_SHOTS_ONLY"] == "review-questions"

    /// P1 page 1: the open review on its first question ("1 of 2"), picked, Next question in its bar. P1: the same review on
    /// its second question, both picked, its bar Request changes · Send answer. P2: the same review delivered with no
    /// verdict (`make mobile-shots SHOTS_ONLY=review-questions`).
    func testTheReviewQuestionsShots() async throws {
        guard let path = ProcessInfo.processInfo.environment["WATCHTOWER_SHOTS_DIR"], Self.onlyReviewQuestions else {
            throw XCTSkip("Only with make mobile-shots SHOTS_ONLY=review-questions")
        }
        let dir = URL(fileURLWithPath: path, isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let (root, demo) = try makeDemoRoot()
        let env = root.env
        try await pollBounded({ Self.isHydrated(env) }, "the demo seed hydrated")
        let now = Date()
        let records = try [(Int64(412), Self.reviewWithQuestions(now: now, open: true)),
                           (Int64(413), Self.reviewWithQuestions(now: now, open: false))]
            .map { try DemoSeed.record(kind: .ownerAsk, id: $0, json: $1, modifiedAt: now) }
        let sealing = DemoSeed.hubTransport(inner: demo.transport, seq: DemoSeed.hubSeq(defaults: demo.defaults, now: now))
        try await sealing.save(records)
        _ = await env.refresh(.pull)
        try await pollBounded({ Set(env.workbenchReplica.snapshot.asks.map(\.id)).isSuperset(of: [412, 413]) }, "the review asks arrived")
        // P1 walks the form as the owner does: a pick on page 1, Next question, a pick on page 2.
        let walked = AskViewModel(askID: 412, drafts: env.askDrafts, answerer: env.askAnswerer)
        let first = try XCTUnwrap(walked.form(snapshot: env.workbenchReplica.snapshot, now: now)?.question)
        walked.pick("B: SQLite table", in: first)
        XCTAssertEqual(walked.form(snapshot: env.workbenchReplica.snapshot, now: now)?.hasNextQuestion, true)
        let host = ScreenshotHost(directory: dir, env: env, linking: root.linking)
        try await host.capture("review-questions-P1a-page-one", NavigationStack {
            AskView(replica: env.workbenchReplica, model: walked)
        })
        walked.next(of: first.count)
        walked.pick("Yes", in: try XCTUnwrap(walked.form(snapshot: env.workbenchReplica.snapshot, now: now)?.question))
        XCTAssertEqual(walked.form(snapshot: env.workbenchReplica.snapshot, now: now)?.canSendReviewPrimary, true)
        try await host.capture("review-questions-P1-open-answered", NavigationStack {
            AskView(replica: env.workbenchReplica, model: walked)
        })
        try await host.capture("review-questions-P2-closed", NavigationStack {
            AskView(replica: env.workbenchReplica, drafts: env.askDrafts, answerer: env.askAnswerer, askID: 413)
        })
        let frames = 3
        let written = try FileManager.default.contentsOfDirectory(atPath: path).filter { $0.hasPrefix("review-questions-") }
        XCTAssertEqual(written.count, 2 * frames)
    }

    /// The mockups' "Session cache: pick A, B or C": open (412) or delivered with its two answers and no verdict (413).
    private static func reviewWithQuestions(now: Date, open: Bool) -> [String: Any] {
        let ago: (TimeInterval) -> Int = { DemoSeed.JSON.stamp(now.addingTimeInterval(-$0)) }
        var fields: [String: Any] = [
            "session_id": 11, "target_id": 415, "kind": "review", "title": "Session cache: pick A, B or C",
            "summary": "The three options and their trade-offs are in the document.", "created_at": ago(600),
            "doc_path": "docs/decisions/session-cache.md", "doc_type": "other", "verdict_optional": open,
            "doc_snapshot": "# Session cache: three options\n\n"
                + "The login redirect reads the session three times per request; each option below caches it once.\n\n"
                + "## A: Redis\n\nFast and shared, one more service to run.\n\n"
                + "## B: SQLite table\n\nNo new service; a write per login.\n\n"
                + "## C: In memory\n\nNothing to run; lost on every restart.\n",
            "payload": ["focus": [Any](), "checklist": [Any](), "questions": [
                ["id": "backend", "question": "Which cache backend for the session store?", "options": [
                    ["label": "A: Redis"], ["label": "B: SQLite table", "recommended": true], ["label": "C: In memory"]
                ]],
                ["id": "flag", "question": "Ship behind a flag?", "options": [["label": "Yes"], ["label": "No"]]]
            ]]
        ]
        if !open {
            fields["status"] = "delivered"
            fields["created_at"] = ago(86_400)
            fields["answered_at"] = ago(80_000)
            fields["delivered_at"] = ago(79_000)
            fields["answer"] = [
                "verdict": "", "checklist": [Any](), "comments": [Any](), "note": "",
                "answers": [["id": "backend", "labels": ["B: SQLite table"], "other": ""], ["id": "flag", "labels": ["Yes"], "other": ""]]
            ]
        }
        return DemoSeed.JSON.ask(open ? 412 : 413, workbench: DemoSeed.acmeID, fields)
    }
}
