import AppKit
import GRDB
import ChatUI
import SwiftUI
import XCTest
@testable import WatchtowerDesktop
import WatchtowerChatText
import WatchtowerCore
import WatchtowerTestSupport

/// The spec review screen's shots (spec 2026-10-25 §7, mockup
/// `docs/design/mockups/spec-review/flow.html`): Meaning, Chapters and
/// Wrap-up over one finished review of the `acme` workbench's spec, the
/// running reviewer's page, and the classic view's banner. Built once and
/// reused for light and dark.
@MainActor
enum SpecReviewShotFixtures {
    private static var built: [String: (model: SpecReviewModel, path: String)] = [:]

    static func cleanUp() {
        built.values.forEach { TestDatabase.cleanup(path: $0.path) }
        built = [:]
    }

    private static let sections: [(heading: String, body: String)] = [
        ("# Mute a channel for a day", "The owner can mute a noisy channel for a day without leaving it."),
        ("## Goal", "The owner can mute a channel for a day, and it comes back on its own."),
        ("## Behaviour", "Muting lasts twenty-four hours. A muted channel shows a bell with a slash in the sidebar."),
        ("## Decisions", "- Mute state lives in the local database. (ask #41)\n- The sidebar refreshes once a minute. (conversation)"),
        ("## Tests", "A test mutes a channel and checks it is back after a day.")
    ]

    private static var snapshot: String {
        sections.map { "\($0.heading)\n\($0.body)\n\n" }.joined()
    }

    private static func chapters() -> [[String: Any]] {
        var offset = 0
        return sections.enumerated().map { index, section in
            let length = "\(section.heading)\n\(section.body)\n\n".utf8.count
            defer { offset += length }
            let heading = section.heading.trimmingCharacters(in: CharacterSet(charactersIn: "# "))
            return ["key": "ch:\(index)", "heading": heading, "start": offset, "end": offset + length]
        }
    }

    /// An agent's run-on "what changed" line, shown as a list.
    private static let changes = "Goal says the channel comes back on its own; mentions still notify while muted; "
        + "the sidebar greys a muted channel instead of the bell; a followed thread stays loud; "
        + "the expiry test covers a mute across midnight"

    /// The summary's theses (spec 2026-11-08 §4), each quoting the snapshot.
    private static func theses() -> [[String: Any]] {
        func thesis(
            _ key: String,
            _ kind: String,
            _ text: String,
            _ chapter: String,
            _ heading: String,
            _ quote: String
        ) -> [String: Any] {
            ["key": key, "kind": kind, "text": text, "chapter": chapter, "where": ["heading": heading, "quote": quote]]
        }
        return [
            thesis("th:goal", "goal", "Mute a noisy channel for a day without leaving it", "ch:1", "Goal",
                   "The owner can mute a channel for a day, and it comes back on its own."),
            thesis("th:store", "decision", "Mute state lives in the local database", "ch:3", "Decisions",
                   "Mute state lives in the local database."),
            thesis("th:refresh", "decision", "The sidebar refreshes once a minute", "ch:3", "Decisions",
                   "The sidebar refreshes once a minute."),
            thesis("th:bell", "owner_change", "A muted channel shows a bell with a slash in the sidebar", "ch:2",
                   "Behaviour", "A muted channel shows a bell with a slash in the sidebar."),
            thesis("th:longer", "non_goal", "No mute longer than a day", "ch:2", "Behaviour", "Muting lasts twenty-four hours."),
            thesis("th:risk", "risk", "A mute can end up to a minute late", "ch:3", "Decisions",
                   "The sidebar refreshes once a minute.")
        ]
    }

    private static func resultJSON() throws -> String {
        func agreement(
            _ key: String,
            _ text: String,
            _ status: String,
            _ chapter: String,
            note: String,
            source: (kind: String, ref: String, quote: String, speaker: String)?,
            anchor: (String, String)?,
            severity: String = ""
        ) -> [String: Any] {
            var out: [String: Any] = ["key": key, "text": text, "status": status, "chapter": chapter, "note": note]
            if !severity.isEmpty { out["severity"] = severity }
            if let source {
                out["source"] = ["kind": source.kind, "ref": source.ref, "quote": source.quote, "speaker": source.speaker]
            }
            if let anchor { out["where"] = ["heading": anchor.0, "quote": anchor.1] }
            return out
        }
        let result: [String: Any] = [
            "summary": "The spec carries the idea. One promise has no task, and the refresh interval was chosen without you.",
            "brief": "A one-day mute for a noisy channel, for the owner who wants quiet without leaving it. "
                + "The channel comes back on its own after a day, and the sidebar shows which channels are muted.",
            "theses": theses(),
            "idea": [
                "owner_quote": "let me mute a noisy channel for a day, and bring it back by itself",
                "goal_quote": "The owner can mute a channel for a day, and it comes back on its own.",
                "verdict": "matches", "note": "Same scope; nothing narrowed.",
                "owner_source": ["kind": "conversation", "ref": "entry:4", "quote": "let me mute", "speaker": "owner"]
            ],
            "agreements": [
                agreement("ag:1", "A mute lasts one day", "as_agreed", "ch:2", note: "Stated in Behaviour.",
                          source: ("ask", "ask:41", "a day is enough", "owner"),
                          anchor: ("Behaviour", "Muting lasts twenty-four hours.")),
                agreement("ag:2", "The channel comes back on its own", "as_agreed", "ch:1", note: "",
                          source: ("conversation", "entry:4", "bring it back by itself", "owner"),
                          anchor: ("Goal", "it comes back on its own")),
                agreement("ag:3", "Muted channels look different in the sidebar", "differs", "ch:2",
                          note: "You asked for the channel to be greyed out; the spec draws a bell with a slash.",
                          source: ("conversation", "entry:7", "just grey it out", "owner"),
                          anchor: ("Behaviour", "A muted channel shows a bell with a slash in the sidebar."), severity: "major"),
                agreement("ag:4", "Mentions still notify while muted", "missing", "ch:2",
                          note: "Agreed in the discussion; the spec does not say it.",
                          source: ("conversation", "entry:9", "mentions should still reach me", "owner"), anchor: nil,
                          severity: "blocker"),
                agreement("ag:5", "A test covers the expiry", "as_agreed", "ch:4", note: "",
                          source: ("ask", "ask:41", "test that it comes back", "owner"),
                          anchor: ("Tests", "checks it is back after a day"))
            ],
            "decided_alone": [
                ["key": "da:1", "text": "The sidebar refreshes once a minute", "chapter": "ch:3", "severity": "minor",
                 "note": "Nobody asked for a minute; a mute ending is then up to a minute late.",
                 "where": ["heading": "Decisions", "quote": "The sidebar refreshes once a minute."]],
                ["key": "da:2", "text": "Mute state lives in the local database", "chapter": "ch:3", "severity": "minor",
                 "note": "Fits the app.",
                 "where": ["heading": "Decisions", "quote": "Mute state lives in the local database."]]
            ],
            "blind_spots": [
                ["key": "bs:1", "text": "Threads of a muted channel", "chapter": "ch:2", "severity": "major",
                 "why": "A reply in a thread you follow would stay silent for a day.",
                 "evidence": ["path": "internal/notify/mute.go", "line": 42]]
            ],
            "checks": [
                ["key": "ck:1", "chapter": "ch:2", "lens": "promises", "question": "Does every promise have a task?",
                 "answer": "concern", "severity": "major", "note": "Mentions while muted have none."],
                ["key": "ck:2", "chapter": "ch:2", "lens": "done", "question": "Is there a done criterion?",
                 "answer": "ok", "note": ""],
                ["key": "ck:3", "chapter": "ch:4", "lens": "tests", "question": "Is the expiry tested?", "answer": "ok", "note": ""]
            ],
            "resolved": [
                ["comment_quote": "name what happens after a day", "status": "resolved", "note": "Goal now says it comes back."]
            ],
            "chapters": chapters(),
            "notes": ["The conversation was trimmed to its last 200 entries."],
            "code_read": true,
            "dropped": 1
        ]
        let data = try JSONSerialization.data(withJSONObject: result, options: [.sortedKeys])
        return String(bytes: data, encoding: .utf8) ?? "{}"
    }

    /// A finished author loop that ran out of time (spec 2026-10-26 §6):
    /// two disputes — one the reviewer kept, one the author never answered —
    /// and three fixes the reviewer confirmed.
    private static func loopLedgerJSON() throws -> String {
        func entry(
            _ key: String,
            _ text: String,
            round: Int,
            settled: Int,
            verdict: String,
            note: String,
            reply: (String, String)?,
            anchor: (String, String)?,
            kind: String = "agreement",
            severity: String = ""
        ) -> [String: Any] {
            var out: [String: Any] = ["key": key, "kind": kind, "text": text, "note": "", "round": round,
                                      "verdict": verdict, "verdict_note": note, "settled": settled]
            if !severity.isEmpty { out["severity"] = severity }
            if let reply { out["reply"] = ["key": key, "reply": reply.0, "note": reply.1] }
            if let anchor { out["where"] = ["heading": anchor.0, "quote": anchor.1] }
            return out
        }
        let ledger: [[String: Any]] = [
            entry("ag:4", "Mentions still notify while muted", round: 1, settled: 2, verdict: "resolved",
                  note: "Behaviour now says it.", reply: ("fixed", "Added a line to Behaviour."), anchor: nil, severity: "blocker"),
            entry("ag:3", "Muted channels look different in the sidebar", round: 1, settled: 2, verdict: "disputed",
                  note: "You asked for grey; a bell with a slash is a different design.",
                  reply: ("disagree", "A bell is what every other app does; grey reads as disabled."),
                  anchor: ("Behaviour", "A muted channel shows a bell with a slash in the sidebar."), severity: "major"),
            entry("bs:1", "Threads of a muted channel", round: 1, settled: 2, verdict: "resolved",
                  note: "", reply: ("fixed", ""), anchor: nil, kind: "blind_spot", severity: "major"),
            entry("ck:1", "Does every promise have a task?", round: 2, settled: 3, verdict: "resolved",
                  note: "", reply: ("fixed", "Tests now cover mentions while muted."), anchor: nil, kind: "check",
                  severity: "major"),
            entry("da:1", "The sidebar refreshes once a minute", round: 2, settled: 3, verdict: "unsettled",
                  note: "The author did not answer", reply: nil,
                  anchor: ("Decisions", "The sidebar refreshes once a minute."), kind: "decided_alone", severity: "minor")
        ]
        let data = try JSONSerialization.data(withJSONObject: ledger, options: [.sortedKeys])
        return String(bytes: data, encoding: .utf8) ?? "[]"
    }

    /// A loop seeded from the owner's Request changes (spec 2026-11-08 §1):
    /// the owner's two items — one the author fixed, one still disputed —
    /// beside a fix of the reviewer's and a finding the author never answered.
    private static func ownerItemsLedgerJSON() throws -> String {
        func entry(
            _ key: String,
            _ kind: String,
            _ text: String,
            round: Int,
            settled: Int,
            verdict: String,
            note: String,
            reply: (String, String)?,
            severity: String = ""
        ) -> [String: Any] {
            var out: [String: Any] = ["key": key, "kind": kind, "text": text, "note": "", "round": round,
                                      "verdict": verdict, "verdict_note": note, "settled": settled]
            if !severity.isEmpty { out["severity"] = severity }
            if let reply { out["reply"] = ["key": key, "reply": reply.0, "note": reply.1] }
            return out
        }
        let ledger: [[String: Any]] = [
            entry("ow:1", "owner_comment", "Grey a muted channel out instead of the bell", round: 1, settled: 2,
                  verdict: "resolved", note: "Behaviour now greys it out.", reply: ("fixed", "Behaviour greys a muted channel.")),
            entry("ow:2", "owner_comment", "Say what a followed thread does while muted", round: 1, settled: 3,
                  verdict: "disputed", note: "A followed thread is still not covered.",
                  reply: ("disagree", "Threads follow their channel; nothing to add.")),
            entry("da:1", "decided_alone", "The sidebar refreshes once a minute", round: 2, settled: 3,
                  verdict: "resolved", note: "", reply: ("fixed", "The sidebar now refreshes when a mute ends."), severity: "minor"),
            entry("bs:2", "blind_spot", "Undo a mute before the day is over", round: 3, settled: 0,
                  verdict: "unsettled", note: "", reply: nil, severity: "major")
        ]
        let data = try JSONSerialization.data(withJSONObject: ledger, options: [.sortedKeys])
        return String(bytes: data, encoding: .utf8) ?? "[]"
    }

    /// A finished loop model: `ownerItems` picks the seeded ledger (no
    /// picks made), else the default one with its two picks.
    static func loopModel(_ key: String, end: String, round: Int, ownerItems: Bool = true) throws -> SpecReviewModel {
        try model(key, status: "done", withResult: true, loop: true, loopEnd: end, loopRound: round, ownerItems: ownerItems)
    }

    /// One model per state, built on its own test database.
    static func model(
        _ key: String,
        status: String,
        withResult: Bool,
        loop: Bool = false,
        loopEnd: String = "timeout",
        loopRound: Int = 3,
        ownerItems: Bool = false,
        payload: String? = nil
    ) throws -> SpecReviewModel {
        if let entry = built[key] { return entry.model }
        let (pool, path) = try TestDatabase.createPool()
        let snapshot = snapshot
        let result = withResult ? try resultJSON() : ""
        let (projectID, askID) = try pool.write { db -> (Int64, Int64) in
            let project = try TestDatabase.insertWorkbench(db, name: "acme", folder: "/tmp/acme")
            let id = try TestDatabase.insertOwnerAsk(db, projectID: project, kind: "review", docPath: "docs/specs/channel-mute.md")
            try db.execute(sql: """
                UPDATE owner_asks SET doc_snapshot = ?, title = 'Review the channel mute spec',
                    summary = 'Second round: the expiry is now in Goal.', changes = ?
                WHERE id = ?
                """, arguments: [snapshot, changes, id])
            if let payload {
                try db.execute(sql: "UPDATE owner_asks SET payload = ? WHERE id = ?", arguments: [payload, id])
            }
            try db.execute(sql: """
                INSERT INTO spec_reviews (ask_id, status, reason, model, result, queued_at)
                VALUES (?, ?, ?, 'opus', ?, '2026-10-25T10:00:00Z')
                """, arguments: [id, status, status == "failed" ? "the reviewer ran out of time after 10 minutes" : "", result])
            if loop {
                try db.execute(sql: """
                    UPDATE spec_reviews SET loop = 'owner', round = ?, loop_end = ?, ledger = ? WHERE ask_id = ?
                    """, arguments: [loopRound, loopEnd, ownerItems ? try ownerItemsLedgerJSON() : try loopLedgerJSON(), id])
            } else if withResult {
                // A comment from the previous run, whose finding the re-run dropped.
                try db.execute(sql: """
                    INSERT INTO spec_review_marks (ask_id, item_key, state, body, about, updated_at)
                    VALUES (?, 'ag:old', 'comment', ?, ?, '2026-10-25T09:00:00Z')
                    """, arguments: [id, "Say what a mention does while muted.", "Mentions are not covered"])
            }
            return (project, id)
        }
        let defaults = UserDefaults(suiteName: DesignShotFixtures.defaultsSuite) ?? .standard
        let asks = OwnerAsksViewModel(dbPool: pool, terminalCenter: nil, lineDelivery: SessionLineDelivery(terminalCenter: nil),
                                      defaults: defaults)
        var made: SpecReviewModel?
        let task = Task {
            await asks.load(projectID: projectID)
            guard let ask = asks.openAsks[projectID]?.first(where: { $0.id == askID }) else { return }
            let model = SpecReviewModel(ask: ask, dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()),
                                        asks: asks)
            await model.load()
            if loop, ownerItems {
                // Nothing picked: every card shows its buttons.
            } else if loop {
                _ = await model.pick("ag:3", reviewerRight: true, body: "Grey, as we agreed.").value
                _ = await model.reopen("bs:1", body: "Say what a followed thread does while muted.").value
            } else if withResult {
                await model.mark("ag:3", .comment, body: "Grey it out as agreed; the bell is too loud.")
                // A picked Fix without words keeps Add Comment; a check marked Checked.
                await model.mark("bs:1", .comment)
                await model.mark("ck:2", .ok)
                await model.mark("ch:0", .viewed)
                await model.mark("ch:1", .viewed)
                model.chapterKey = "ch:2"
            }
            made = model
        }
        let deadline = Date().addingTimeInterval(5)
        while made == nil, Date() < deadline {
            RunLoop.main.run(until: Date().addingTimeInterval(0.01))
        }
        task.cancel()
        guard let made else { throw CocoaError(.featureUnsupported) }
        built[key] = (made, path)
        return made
    }

    static func view(_ make: () throws -> AnyView) -> AnyView {
        do {
            return try make()
        } catch {
            XCTFail("spec review shot fixture failed: \(error)")
            return AnyView(Text("fixture failed: \(String(describing: error))").foregroundStyle(.red))
        }
    }

    /// The screen over the drawer's footer, as the drawer stacks them:
    /// Dismiss, then the screen's Request changes (N) / Approve.
    static func withFooter(_ model: SpecReviewModel, _ screen: some View) -> AnyView {
        AnyView(VStack(spacing: 0) {
            screen.frame(maxHeight: .infinity)
            Divider()
            footer(model)
        }
        .background(Color(nsColor: .textBackgroundColor)))
    }

    private static func footer(_ model: SpecReviewModel) -> some View {
        HStack(spacing: Spacing.regular) {
            Button("Dismiss") {}
            Spacer()
            SpecReviewVerdictButtons(model: model)
        }
        .padding(Spacing.cozy)
    }

    static func screen(_ phase: ReviewPhase) -> AnyView {
        view {
            let model = try model("done", status: "done", withResult: true)
            model.phase = phase
            let ask = model.ask
            // Threads on (Discuss offered); one finding has a folded thread.
            return withFooter(model, SpecReviewView(model: model, onReadSpec: {}, askContext: { OwnerAskHeaderCard(ask: ask) })
                .environment(\.specReviewThreads, threads(["ag:3": threadContent("folded")])))
        }
    }

    /// A finished author loop: Decide with its disputes and the fixes.
    static func loop() -> AnyView {
        view {
            let model = try model("loop", status: "done", withResult: true, loop: true)
            model.phase = .wrapup
            return withFooter(model, SpecReviewView(model: model) {})
        }
    }

    /// A finished loop's chapter: Fix and Comment on each finding.
    static func loopChapters() -> AnyView {
        view {
            let model = try model("loop", status: "done", withResult: true, loop: true)
            model.phase = .chapters
            model.chapterKey = "ch:2"
            return withFooter(model, SpecReviewView(model: model) {})
        }
    }

    /// The ask's unanswered question above the verdicts, over a chapter:
    /// the drawer's own panel, card and answer bar (board #2787).
    static func openQuestion() -> AnyView {
        view {
            let model = try model("question", status: "done", withResult: true, payload: """
                {"questions":[{"id":"q1","question":"May a muted channel still show mentions?","options":[
                {"label":"No, stay silent","description":"As agreed in the first round."},
                {"label":"Yes, mentions only","description":"A mention lifts the mute for one message."}]}]}
                """)
            model.phase = .chapters
            model.chapterKey = "ch:1"
            let ask = model.ask
            let draft = OwnerAskDrawer.questionDraft(
                picks: .constant([:]), editable: true, onKey: nil, fieldFocus: nil, stop: nil, onLeaveField: nil, explain: nil
            )
            return AnyView(VStack(spacing: 0) {
                SpecReviewView(model: model) {}
                    .environment(\.specReviewThreads, threads([:]))
                    .frame(maxHeight: .infinity)
                Divider()
                SpecReviewQuestionsPanel(model: model) {
                    QuestionPartView(card: ChatQuestionCard(questions: ask.payload.questions), draft: draft)
                        .environment(\.chatUIStyle, DesignKitChatStyle(look: .ask))
                }
                Divider()
                OwnerAskAnswerBar(asks: model.asks, ask: ask, showsVerdicts: false, specReview: model, statusLine: "")
            }
            .background(Color(nsColor: .textBackgroundColor)))
        }
    }

    /// The footer with nothing to send back (Approve on) and with comments
    /// (Request changes (N) on, Approve off).
    static func footers() -> AnyView {
        view {
            let empty = try model("running", status: "running", withResult: false)
            let marked = try model("done", status: "done", withResult: true)
            return AnyView(VStack(spacing: 0) {
                footer(empty)
                Divider()
                footer(marked)
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top)
            .background(Color(nsColor: .textBackgroundColor)))
        }
    }

    static func running() -> AnyView {
        view {
            let model = try model("running", status: "running", withResult: false)
            // Threads on: the whole document can be discussed before a result.
            return AnyView(SpecReviewView(model: model) {}
                .environment(\.specReviewThreads, threads([:]))
                .background(Color(nsColor: .textBackgroundColor)))
        }
    }

    /// The classic view's strips: a finished review's banner, a failed one's reason.
    static func strips() -> AnyView {
        view {
            let done = try model("done", status: "done", withResult: true)
            let failed = try model("failed", status: "failed", withResult: false)
            let open: () -> Void = {}
            return AnyView(VStack(alignment: .leading, spacing: Spacing.medium) {
                SpecReviewStatusView(model: done, style: .strip, onOpenFindings: open)
                SpecReviewStatusView(model: failed, style: .strip)
            }
            .padding(Spacing.medium)
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
            .background(Color(nsColor: .textBackgroundColor)))
        }
    }
}
