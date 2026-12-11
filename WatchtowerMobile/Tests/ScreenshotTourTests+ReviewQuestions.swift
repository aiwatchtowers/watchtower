import SwiftUI
import WatchtowerKit
import XCTest
@testable import WatchtowerMobile

/// Board #1260's frames of the tour (spec 2026-12-11 §5.3, mockups P1/P2): a review with questions the hub marks
/// verdict-optional, open with every question answered, and the same review closed without a verdict.
extension ScreenshotTourTests {
    /// `SHOTS_ONLY=review-questions` runs `testTheReviewQuestionsShots` alone.
    static let onlyReviewQuestions = ProcessInfo.processInfo.environment["WATCHTOWER_SHOTS_ONLY"] == "review-questions"

    /// P1: the open review, both questions picked, its bar Request changes · Send answer. P2: the same review
    /// delivered with no verdict (`make mobile-shots SHOTS_ONLY=review-questions`).
    func testTheReviewQuestionsShots() async throws {
        guard let path = ProcessInfo.processInfo.environment["WATCHTOWER_SHOTS_DIR"], Self.onlyReviewQuestions else {
            throw XCTSkip("Only with make mobile-shots SHOTS_ONLY=review-questions")
        }
        let dir = URL(fileURLWithPath: path, isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let (root, demo) = try makeDemoRoot()
        let env = root.env
        try await poll({ Self.isHydrated(env) }, "the demo seed hydrated")
        let now = Date()
        let records = try [(Int64(412), Self.reviewWithQuestions(now: now, open: true)),
                           (Int64(413), Self.reviewWithQuestions(now: now, open: false))]
            .map { try DemoSeed.record(kind: .ownerAsk, id: $0, json: $1, modifiedAt: now) }
        let sealing = DemoSeed.hubTransport(inner: demo.transport, seq: DemoSeed.hubSeq(defaults: demo.defaults, now: now))
        try await sealing.save(records)
        _ = await env.refresh(.pull)
        try await pollBounded({ Set(env.workbenchReplica.snapshot.asks.map(\.id)).isSuperset(of: [412, 413]) }, "the review asks arrived")
        env.askDrafts.update(412) { draft in
            draft.picks = ["backend": AskQuestionPick(labels: ["B: SQLite table"]), "flag": AskQuestionPick(labels: ["Yes"])]
        }
        let host = ScreenshotHost(directory: dir, env: env, linking: root.linking)
        let frames: [(String, Int64)] = [("review-questions-P1-open-answered", 412), ("review-questions-P2-closed", 413)]
        for (name, id) in frames {
            try await host.capture(name, NavigationStack {
                AskView(replica: env.workbenchReplica, drafts: env.askDrafts, answerer: env.askAnswerer, askID: id)
            })
        }
        let written = try FileManager.default.contentsOfDirectory(atPath: path).filter { $0.hasPrefix("review-questions-") }
        XCTAssertEqual(written.count, 2 * frames.count)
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
