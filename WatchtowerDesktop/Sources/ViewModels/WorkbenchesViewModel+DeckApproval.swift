import Foundation
import WatchtowerCore

/// **Approve** pressed on the owner's Stream Deck (spec 2026-12-25 Stream Deck
/// reviews §4, AGENT-07).
extension WorkbenchesViewModel {
    /// Approves the review `ask` as its drawer's **Approve** does: the same
    /// margin comments, note, Fix texts and delivery. Refuses when the review
    /// is not ready for the deck, or when a comment on it is not finished:
    /// the answer closes the drawer, and that text would be lost. The drawer
    /// then says why. `recheck` is the receiver's own last check (switch, age,
    /// lock), run once the reads and the Fix writes are done; its refusal
    /// shows nothing. Nil = handed to `answerQuick`, which reports its own failures.
    ///
    /// The caller has verified the message; `ask` is as stored.
    func approveFromDeck(
        _ ask: OwnerAsk,
        threadCenter: SpecReviewThreadCenter?,
        commitText: () -> Void,
        isComposing: () -> Bool,
        recheck: () -> StreamDeckAnswerReceiver.Refusal?
    ) async -> StreamDeckAnswerReceiver.Refusal? {
        func refuse(_ refusal: StreamDeckAnswerReceiver.Refusal, _ reason: String) -> StreamDeckAnswerReceiver.Refusal {
            asks.reportDeckRefusal(askID: ask.id, "The Stream Deck did not approve this: \(reason)")
            return refusal
        }
        let openHere = "open the review here."

        commitText()
        guard let cli else { return refuse(.notOpenYet, openHere) }
        // A comment whose write ends during the load may be missing from it.
        let unsavedBeforeLoad = asks.hasUnsavedComment(askID: ask.id)
        let model = SpecReviewModel(ask: ask, dbPool: dbPool, cli: cli, asks: asks, threadCenter: threadCenter)
        await model.load()
        guard model.lastError == nil else { return refuse(.readFailed, openHere) }
        guard SpecReviewLoop.readyForDeck(docType: ask.docType, row: model.row),
              model.row?.resultUnreadable != true, !model.needsApproveConfirm, model.answerBlocker == nil else {
            return refuse(.notApprovable, openHere)
        }

        func refuseUnfinished() -> StreamDeckAnswerReceiver.Refusal {
            let elsewhere = isComposing() || model.fixDrafts.values.contains(where: \.isDrafting)
            if !elsewhere, asks.holdsComposerText(askID: ask.id) {
                // Any other document is open in the drawer itself.
                let place = ["spec", "plan"].contains(ask.docType)
                    ? " in the document (Read the spec, if it is not open)" : ""
                return refuse(.commentOpen, "a comment on the document is not finished. "
                    + "Select a passage\(place) and press Comment to see it.")
            }
            guard !elsewhere, let title = asks.unsentDiscussionTitle(askID: ask.id) else {
                return refuse(.commentOpen, "a comment is not finished.")
            }
            return refuse(.commentOpen, "you have an unsent message in the discussion of “\(title)”.")
        }
        func hasUnfinished() -> Bool {
            asks.hasUnsavedComment(askID: ask.id) || model.fixDrafts.values.contains(where: \.isDrafting)
        }
        if unsavedBeforeLoad || hasUnfinished() { return refuseUnfinished() }
        let fixNotSaved = "a Fix comment could not be saved."
        guard await model.flushFixDrafts() else { return refuse(.commentNotSaved, fixNotSaved) }
        if let refusal = recheck() { return refusal }
        // The last look: nothing may suspend between it and the call of
        // `answerQuick`. That one reads and writes on its own, as for the Mac.
        if isComposing() || hasUnfinished() { return refuseUnfinished() }
        // The saves above close every field, so words here came during them.
        let hasUnsavedFix = model.fixDrafts.values.contains {
            !$0.text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        }
        if hasUnsavedFix { return refuse(.commentNotSaved, fixNotSaved) }
        await answerQuick(ask, with: model.answer(verdict: .approved))
        return nil
    }
}
