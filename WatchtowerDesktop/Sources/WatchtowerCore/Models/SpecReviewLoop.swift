import Foundation

/// One author-loop item (Go `specreview.AuthorItem`). Enums stay strings so a
/// value this build does not know is shown neutrally.
package struct SpecReviewLoopItem: Decodable, Equatable, Sendable {
    package struct Reply: Decodable, Equatable, Sendable {
        package var key: String
        /// `fixed` or `disagree`.
        package var reply: String
        package var note: String

        package init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: Keys.self)
            key = try c.decodeIfPresent(String.self, forKey: .key) ?? ""
            reply = try c.decodeIfPresent(String.self, forKey: .reply) ?? ""
            note = try c.decodeIfPresent(String.self, forKey: .note) ?? ""
        }

        private enum Keys: String, CodingKey { case key, reply, note }
    }

    package var key: String
    /// `agreement`, `decided_alone`, `blind_spot`, `check`, or
    /// `owner_comment`: the owner's own comment carried into a loop seeded
    /// from their **Request changes** (spec 2026-11-08 §1, D8).
    package var kind: String
    package var text: String
    package var note: String
    package var anchor: SpecReviewResult.Anchor?
    package var round: Int
    package var reply: Reply?
    /// Set when the finding was raised, kept through the loop.
    package var severity: SpecReviewSeverity?
    /// The owner asked for it (Go `AuthorItem.Owner`): a comment of their
    /// **Request changes**, a Fix on a finding or a finding added from a
    /// thread, whatever its kind. False on rows written before the flag.
    package var owner: Bool

    package init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: Keys.self)
        key = try c.decodeIfPresent(String.self, forKey: .key) ?? ""
        kind = try c.decodeIfPresent(String.self, forKey: .kind) ?? ""
        text = try c.decodeIfPresent(String.self, forKey: .text) ?? ""
        note = try c.decodeIfPresent(String.self, forKey: .note) ?? ""
        anchor = try c.decodeIfPresent(SpecReviewResult.Anchor.self, forKey: .anchor)
        round = try c.decodeIfPresent(Int.self, forKey: .round) ?? 0
        reply = try c.decodeIfPresent(Reply.self, forKey: .reply)
        severity = SpecReviewSeverity(raw: try c.decodeIfPresent(String.self, forKey: .severity))
        owner = try c.decodeIfPresent(Bool.self, forKey: .owner) ?? false
    }

    /// The owner's own item: flagged by Go, or an `owner_comment` (always
    /// the owner's, also on a row written before the flag).
    package var isOwners: Bool { owner || kind == SpecReviewLoop.ownerCommentKind }

    private enum Keys: String, CodingKey {
        case key, kind, text, note, round, reply, severity, owner
        case anchor = "where"
    }
}

/// A ledger row (Go `specreview.LedgerEntry`): the item fields flattened plus
/// the reviewer's verdict.
package struct SpecReviewLedgerEntry: Decodable, Equatable, Sendable {
    package var item: SpecReviewLoopItem
    /// `resolved`, `disputed` or `unsettled`.
    package var verdict: String
    package var verdictNote: String
    package var settled: Int

    package init(from decoder: Decoder) throws {
        item = try SpecReviewLoopItem(from: decoder)
        let c = try decoder.container(keyedBy: Keys.self)
        verdict = try c.decodeIfPresent(String.self, forKey: .verdict) ?? ""
        verdictNote = try c.decodeIfPresent(String.self, forKey: .verdictNote) ?? ""
        settled = try c.decodeIfPresent(Int.self, forKey: .settled) ?? 0
    }

    private enum Keys: String, CodingKey {
        case verdict, settled
        case verdictNote = "verdict_note"
    }
}

/// Pure reads over a row's author loop.
package enum SpecReviewLoop {
    /// Findings the two sides argued over: the reviewer kept one after the
    /// author's fix, or the author disagreed and the loop ended first.
    package static func disputed(_ row: SpecReviewRow) -> [SpecReviewLedgerEntry] {
        row.ledger.filter { $0.verdict == "disputed" || ($0.verdict == "unsettled" && isDisagree($0)) }
    }

    /// Findings the author never answered, or answered with a fix nobody
    /// checked: the loop ended first (a last round's new findings at the
    /// cap, a timeout, Show Now). Nobody argued over them.
    package static func unanswered(_ row: SpecReviewRow) -> [SpecReviewLedgerEntry] {
        row.ledger.filter { $0.verdict == "unsettled" && !isDisagree($0) }
    }

    package static func isDisagree(_ entry: SpecReviewLedgerEntry) -> Bool {
        entry.item.reply?.reply == "disagree"
    }

    /// Findings the author fixed and the reviewer confirmed: `resolved`
    /// after a `fixed` reply (spec §6). One resolved after the author's
    /// `disagree` (the reviewer accepted the reason) fixed nothing and is
    /// settled, so it is in neither list.
    package static func fixed(_ row: SpecReviewRow) -> [SpecReviewLedgerEntry] {
        row.ledger.filter { $0.verdict == "resolved" && $0.item.reply?.reply != "disagree" }
    }

    /// The owner's own item in a loop seeded from **Request changes** (Go
    /// `specreview.KindOwnerComment`).
    package static let ownerCommentKind = "owner_comment"

    /// An unsettled item's note when the loop stalled and the author gave no
    /// reason (Go `stalledNote`): the loop's end line says it once, so a card
    /// does not repeat it.
    package static let stalledNote = "The reviewer and the author stopped making progress"

    /// Whether the author fixed the owner's own item (`isOwners`: a margin
    /// comment, a Fix on any finding, an added thread finding), in the
    /// owner's words; nil for the reviewer's findings. Fixed = resolved after
    /// a `fixed` reply, as `fixed` reads it.
    package static func ownerItemLine(_ entry: SpecReviewLedgerEntry) -> String? {
        guard entry.item.isOwners else { return nil }
        let fixed = entry.verdict == "resolved" && !isDisagree(entry)
        return fixed ? "Your item — fixed by the author" : "Your item — still open"
    }

    package static func endedEarly(_ row: SpecReviewRow) -> Bool {
        !["settled", ""].contains(row.loopEnd)
    }

    /// The reviewer left nothing for the owner to decide, so the Stream Deck
    /// may approve the review (spec 2026-12-25 Stream Deck reviews §1, rule
    /// 3; the plugin's SQL holds the same rule, and
    /// `streamdeck/testdata/review-ready.json` keeps the two equal). A spec or
    /// a plan needs a settled loop with every finding resolved, whatever the
    /// owner marked since; any other document has no reviewer.
    package static func readyForDeck(docType: String, row: SpecReviewRow?) -> Bool {
        guard ["spec", "plan"].contains(docType) else { return row == nil }
        guard let row else { return false }
        return row.status == .done && row.loop == .owner && row.loopEnd == "settled"
            && !row.loopUnreadable && row.ledger.allSatisfy { $0.verdict == "resolved" }
    }

    package static func endLine(_ row: SpecReviewRow) -> String? {
        switch row.loopEnd {
        case "stalled": return "The reviewer and the author stopped making progress: these are still open."
        case "cap": return "The reviewer and the author were still going after \(row.round) rounds."
        case "reviewer_failed": return "The reviewer stopped before the loop finished."
        case "session_gone": return "The author's session ended before the loop finished."
        case "timeout": return "The author did not answer the reviewer within 30 minutes."
        case "owner": return "You opened the review before the loop finished."
        default: return nil
        }
    }
}
