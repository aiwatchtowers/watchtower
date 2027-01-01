import Observation
import SwiftUI
import UIKit
import WatchtowerInterface
import WatchtowerKit
import WatchtowerSync

/// The words of a merge card (orchestrator spec §6.6; #3058 put the cards on top of Sessions).
enum WatchmanMergeText {
    static let checking = "Checking…"
    static let openPR = "Open PR"
    static let copy = "Copy"
    static let merged = "I merged it"
    static let settleAnyway = "Settle anyway"
    static let checkAgain = "Check again"

    static func line(_ card: OrchestratorMerge.Card) -> String {
        if !card.notLandedAt.isEmpty {
            return "Not in \(card.base) yet. Watchman could not see this merge. Settle it on your word?"
        }
        let approved = card.hasCI ? (card.pr > 0 ? "approved and green" : "approved") : "approved (this repo has no CI)"
        let why = WatchmanMergeReason.sentence(card.reason, isTask: card.pr == 0, base: card.base)
        if card.pr > 0 {
            return "PR #\(card.pr) is \(approved). \(why ?? "Merging into \(card.base) is yours on this project.")"
        }
        if card.pr == 0 {
            return "Task \(card.title) is \(approved). \(why ?? "Merging it into \(card.base) is yours:")"
        }
        // -1: the tower could not read whether a PR exists, so the line names none.
        return "\(card.title.isEmpty ? "This work" : card.title) is \(approved). Merging it into \(card.base) is yours."
    }

    /// The owner pastes it into a shell: a ref with a shell character goes in single quotes. Git refuses a ref
    /// that starts with "-", so neither can read as an option.
    static func command(_ card: OrchestratorMerge.Card) -> String {
        "git switch \(shellWord(card.base)) && git pull --ff-only && git merge \(shellWord(card.branch)) && git push"
    }

    static func shellWord(_ word: String) -> String {
        let plain = CharacterSet(charactersIn: "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._/-+@,:=")
        if !word.isEmpty, word.unicodeScalars.allSatisfy(plain.contains) { return word }
        return "'" + word.replacingOccurrences(of: "'", with: #"'\''"#) + "'"
    }
}

/// One merge card as Sessions draws it: the hub's merge entry with this phone's last tap on it.
struct WatchmanMergeRow: Equatable, Identifiable {
    enum Button: Equatable { case openPR, copy, merged, settleAnyway, checkAgain }

    let id: String
    let itemID: Int64
    let sessionID: Int64
    let line: String
    let command: String?
    /// What the owner's tap waits for: Checking…, or why a "Settle anyway" has not settled yet; nil with nothing waiting.
    let waiting: String?
    var checking: Bool { waiting != nil }
    let buttons: [Button]
    /// Open PR's page; nil hides Open PR.
    let prURL: URL?
    let failure: String?

    /// The merge entries of `record` in the hub's order. No record (an older Mac, none yet): no cards.
    static func rows(_ record: OrchestratorRecord?, taps: [WatchmanChatClient.Tap]) -> [Self] {
        OrchestratorFeed.entries(record).compactMap { entry in
            guard case let .merge(merge) = entry.body else { return nil }
            return row(entry.id, merge, tap: taps.last { $0.params.params.item == merge.itemID })
        }
    }

    private static func row(_ id: String, _ merge: OrchestratorMerge, tap: WatchmanChatClient.Tap?) -> Self {
        let card = merge.card
        let tapping = tap.map { $0.state.failure == nil } ?? false
        let checking = !merge.ask.isEmpty || tapping
        var buttons: [Button] = []
        if !checking {
            if card.pr > 0, card.prURL != nil { buttons.append(.openPR) }
            if card.pr == 0, card.notLandedAt.isEmpty { buttons.append(.copy) }
            if card.pr == 0, !card.notLandedAt.isEmpty {
                buttons += [.settleAnyway, .checkAgain]
            } else {
                buttons.append(.merged)
            }
        }
        return Self(
            id: id, itemID: merge.itemID, sessionID: merge.sessionID, line: WatchmanMergeText.line(card),
            command: card.pr == 0 && card.notLandedAt.isEmpty ? WatchmanMergeText.command(card) : nil,
            waiting: checking ? merge.heldSettleLine ?? WatchmanMergeText.checking : nil,
            buttons: buttons, prURL: card.prURL, failure: tapping ? nil : tap?.state.failure)
    }
}

private extension WatchmanChatClient.State {
    var failure: String? {
        if case let .failed(text) = self { return text }
        return nil
    }
}

/// One workbench's `orchestrator_feed-<id>` as it lands. A record that does not open or decode keeps the last one.
@MainActor
@Observable
final class WatchmanFeedSource {
    private(set) var record: OrchestratorRecord?
    @ObservationIgnored private var token: AnyObject?

    init(store: ReplicaStore, workbenchID: Int64) {
        token = OrchestratorSetupReader(store: store).observe(.orchestratorFeed, workbenchID: workbenchID) { [weak self] in
            self?.record = Self.next($0, self?.record)
        }
    }

    /// A source over a record already in hand (the shots and the tests).
    init(record: OrchestratorRecord?) {
        self.record = record
    }

    /// No record clears; a record that does not decode keeps the last one.
    static func next(_ payload: Data?, _ last: OrchestratorRecord?) -> OrchestratorRecord? {
        guard payload != nil else { return nil }
        return OrchestratorRecord.decode(payload) ?? last
    }
}

/// The merge cards at the top of Sessions: each says whose merge it is and what to tap once it is done.
struct WatchmanMergeCards: View {
    let rows: [WatchmanMergeRow]
    let tap: (OrchestratorActParams) -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            ForEach(rows) { card($0) }
        }
        .padding(.top, Spacing.regular)
    }

    private func card(_ merge: WatchmanMergeRow) -> some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            Text(merge.line).font(.subheadline)
            if let command = merge.command {
                Text(command).font(TypeScale.code).textSelection(.enabled).watchmanWell()
            }
            if let waiting = merge.waiting {
                Text(waiting).font(TypeScale.meta).foregroundStyle(.secondary)
            }
            HStack(spacing: Spacing.regular) {
                ForEach(merge.buttons, id: \.self) { button in
                    MergeButton(button: button, merge: merge, tap: tap)
                }
            }
            .controlSize(.small)
            if let failure = merge.failure {
                Text(failure).font(TypeScale.meta).foregroundStyle(.red)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .card(.waiting)
    }
}

private struct MergeButton: View {
    @Environment(\.openURL) private var openURL
    let button: WatchmanMergeRow.Button
    let merge: WatchmanMergeRow
    let tap: (OrchestratorActParams) -> Void

    var body: some View {
        switch button {
        case .openPR:
            Button(WatchmanMergeText.openPR) { if let url = merge.prURL { openURL(url) } }.buttonStyle(.bordered)
        case .copy:
            Button(WatchmanMergeText.copy) { UIPasteboard.general.string = merge.command }.buttonStyle(.bordered)
        case .merged, .checkAgain:
            Button(button == .merged ? WatchmanMergeText.merged : WatchmanMergeText.checkAgain) {
                tap(.merged(requestID: UUID().uuidString, item: merge.itemID, anyway: false))
            }
            .buttonStyle(.borderedProminent)
        case .settleAnyway:
            Button(WatchmanMergeText.settleAnyway) {
                tap(.merged(requestID: UUID().uuidString, item: merge.itemID, anyway: true))
            }
            .buttonStyle(.bordered)
        }
    }
}
