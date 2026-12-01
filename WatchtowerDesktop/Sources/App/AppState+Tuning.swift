import Foundation
import WatchtowerCore

extension AppState {
    /// Analytics' tuning panel for one workbench, on its newest tuning
    /// conversation (created on first use); the engine comes from
    /// `embeddedChatCenter`, so a turn outlives the panel. Nil while the
    /// database is not open.
    func makeTuningChat(
        workbenchID: Int64,
        period: @escaping @MainActor () -> AgentAnalyticsCenter.Period
    ) async throws -> TuningChat? {
        guard let pool = databaseManager?.dbPool else { return nil }
        let conversationID = try await TuningChatSurface.latestOrNewConversation(dbPool: pool, writes: chatWrites, workbenchID: workbenchID)
        // Before the catalog's first read this decides draft-only; the
        // controller decides again on `AIModelCatalog.didLoadNotification`.
        let chat = TuningChat(workbenchID: workbenchID, conversationID: conversationID, dbPool: pool,
                              writes: chatWrites, center: embeddedChatCenter, coach: coachCenter,
                              decideTools: { TuningChatSurface.toolsAvailable(provider: nil) }, period: period)
        await chat.refreshCards()
        return chat
    }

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
                                   center: embeddedChatCenter, feedRevision: { [weak inbox] in inbox?.feedRevision ?? 0 }, now: Date.init)
        await chat.refreshCards()
        return chat
    }

    /// What a removed workbench takes with it: its code questions and
    /// usages, its review, its tuning panel and the panel's chat engines.
    func wireWorkbenchRemoved(_ vm: WorkbenchesViewModel) {
        vm.onWorkbenchRemoved = { [weak self, weak codeQuestionCenter, weak codeUsagesCenter, weak vm] id in
            codeQuestionCenter?.workbenchRemoved(id)
            codeUsagesCenter?.workbenchRemoved(id)
            vm?.reviewer?.workbenchRemoved(id)
            vm?.tuningOpen.remove(id)
            vm?.analyticsScroll[id] = nil
            self?.embeddedChatCenter.dropContext(type: TuningChatSurface.contextType, id: String(id))
        }
    }
}
