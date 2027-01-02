import Foundation
import WatchtowerInterface

/// What a "Merge is yours" card says and offers (spec 2026-12-09 §4.2, the
/// texts #2730's): the PR form, the umbrella task form with its command, the
/// "not landed" form, and the "Checking…" state while `watchman.merged`'s
/// check runs ("Not settled yet" while a "Settle anyway" waits for git). One
/// copy for the Mac's journal (`WatchmanMergeCard`, #3058); the phone draws
/// its own from the same card fields.
package struct OrchestratorMergeCardText: Equatable, Sendable {
    package enum Button: Equatable, Sendable {
        /// Opens PR #n in the browser.
        case openPR(Int)
        /// `watchman.merged` with `anyway = false`: Go checks the base.
        case iMergedIt
        /// `watchman.merged` with `anyway = false` again, on a card Go could
        /// not confirm.
        case checkAgain
        /// `watchman.merged` with `anyway = true`: settled on the owner's word.
        case settleAnyway
        /// Copies `command`.
        case copy
    }

    package let line: String
    /// The merge command of a task with no PR; nil otherwise.
    package let command: String?
    package let buttons: [Button]

    /// The PR's own address from the card (https only); nil sends Open PR to the checkout's origin.
    package static func prURL(_ card: WatchmanOwnerMerge.Card?) -> URL? {
        guard let text = card?.prURL, let url = URL(string: text), url.scheme?.lowercased() == "https",
              url.host?.isEmpty == false else { return nil }
        return url
    }

    /// A card whose JSON did not decode is the placeholder: `pr = -1`, no base.
    package init(_ merge: WatchmanOwnerMerge) {
        let card = merge.card
            ?? WatchmanOwnerMerge.Card(pr: -1, prURL: nil, base: "", branch: "", title: "", hasCI: false, notLandedAt: nil)
        if !merge.ask.isEmpty {
            self.init(line: WatchmanHeldSettle.line(ask: merge.ask, held: card.settleHeld) ?? "Checking…",
                      command: nil, buttons: [])
            return
        }
        let base = card.base.isEmpty ? "the base branch" : card.base
        let approved = card.hasCI ? "approved" : "approved (this repo has no CI)"
        if card.notLandedAt != nil {
            let line = "Not in \(base) yet. Watchman could not see this merge. Settle it on your word?"
            switch card.pr {
            case 0: self.init(line: line, command: nil, buttons: [.settleAnyway, .checkAgain])
            case let pr where pr > 0: self.init(line: line, command: nil, buttons: [.openPR(pr), .iMergedIt])
            default: self.init(line: line, command: nil, buttons: [.iMergedIt])
            }
            return
        }
        let why = WatchmanMergeReason.sentence(card.reason, isTask: card.pr == 0, base: base)
        switch card.pr {
        case let pr where pr > 0:
            let green = card.hasCI ? "approved and green" : approved
            self.init(line: "PR #\(pr) is \(green). \(why ?? "Merging into \(base) is yours on this project.")",
                      command: nil, buttons: [.openPR(pr), .iMergedIt])
        case 0:
            let command = card.base.isEmpty || card.branch.isEmpty
                ? nil : Self.command(base: card.base, branch: card.branch)
            self.init(line: "Task \(card.title) is \(approved). \(why ?? "Merging it into \(base) is yours:")",
                      command: command, buttons: command == nil ? [.iMergedIt] : [.copy, .iMergedIt])
        default:
            // `pr = -1`: the PR is unknown — the PR form's second sentence, I merged it only.
            self.init(line: "Merging into \(base) is yours on this project.", command: nil, buttons: [.iMergedIt])
        }
    }

    package init(line: String, command: String?, buttons: [Button]) {
        self.line = line
        self.command = command
        self.buttons = buttons
    }

    /// The umbrella task's merge command, each ref shell-quoted where it
    /// needs it: a branch name may hold `;`, `$(…)` or a quote.
    package static func command(base: String, branch: String) -> String {
        let base = OwnerConfirmRequest.shellQuoted(base)
        let branch = OwnerConfirmRequest.shellQuoted(branch)
        return "git switch \(base) && git pull --ff-only && git merge \(branch) && git push"
    }
}
