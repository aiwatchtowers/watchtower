import Foundation
import WatchtowerCore

extension AppState {
    /// The Inbox's Tune panel (spec 2026-11-28 §4), on the newest Tune
    /// conversation (one started in `folderID` on first use); nil while the
    /// database is not open.
    func makeInboxTuningChat(folderID: Int64) async throws -> InboxTuningChat? {
        guard let pool = databaseManager?.dbPool else { return nil }
        let conversation = try await InboxTuningChatSurface.latestOrNewConversation(
            dbPool: pool, writes: chatWrites, folderID: folderID)
        // Each new Inbox feed re-reads the cards: a decision made elsewhere shows here.
        let inbox = actionStripViewModel
        let chat = InboxTuningChat(folderID: folderID, conversation: conversation, dbPool: pool, writes: chatWrites,
                                   center: embeddedChatCenter, feedRevision: { [weak inbox] in inbox?.feedRevision ?? 0 },
                                   remember: embeddedChats.rememberCenter, now: Date.init)
        await chat.refreshCards()
        return chat
    }

    /// What a removed workbench takes with it: its code questions and
    /// usages, its review, the chats of its spec review threads, its tuning panel and remembered tuning session.
    func wireWorkbenchRemoved(_ vm: WorkbenchesViewModel) {
        vm.onWorkbenchRemoved = { [weak self, weak codeQuestionCenter, weak codeUsagesCenter, weak vm] id in
            self?.specReviewThreadCenter?.workbenchRemoved(id)
            codeQuestionCenter?.workbenchRemoved(id)
            codeUsagesCenter?.workbenchRemoved(id)
            vm?.reviewer?.workbenchRemoved(id)
            vm?.tuningWorkbenchRemoved(id)
            vm?.analyticsScroll[id] = nil
        }
    }
}
