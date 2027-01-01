import ChatUI
import ChatWire
import Foundation

/// The bubbles of the Watchman chat's messages the Mac took and has not started (`ChatTakenMessages`). One message, one
/// bubble: the composer's own until the Mac has it, then this one until its row shows.
extension InboxTuneSession {
    /// A message that left the waiting list because its turn started, while the feed does not show its row yet: the
    /// feed follows the record a step later.
    struct Landing: Equatable {
        let item: ChatTakenMessages.Waiting
        /// The newest owner message the feed showed then.
        let floor: Int64?
    }

    /// The record, the feed or a send moved: whose bubble each message is.
    func syncWaiting() {
        guard client.watchman != nil, let taken = center?.taken, let id = conversation.conversationID else { return }
        let now = taken.waiting(id)
        let record = client.tuneFeed(id)
        let floor = conversation.messages.last { $0.role == "user" }?.id
        let left = lastWaiting.filter { item in !landing.contains { $0.item.id == item.id } }.map { Landing(item: $0, floor: floor) }
        let landed = (landing + left).filter { landing in
            !now.contains { $0.id == landing.item.id }
                && ChatTakenMessages.hasRow(landing.item.text, after: landing.floor, in: record?.feed.messages ?? [])
                && !ChatTakenMessages.hasRow(landing.item.text, after: landing.floor, in: conversation.messages)
        }
        if landing != landed { landing = landed }
        lastWaiting = now
        // Never on an older Mac (no `taken`): nothing else would draw the message there.
        if record?.taken != nil, let key = composer.provisional?.clientKey, key != composer.inFlightKey,
           taken.knows(key, conversation: id) {
            composer.endProvisional(clientKey: key)
        }
    }

    /// Adds the waiting messages to the feed's context, in place of the composer's own bubble of one of them.
    func addWaiting(to context: inout ChatFeedContext) {
        guard client.watchman != nil, let taken = center?.taken, let id = conversation.conversationID else { return }
        let items = taken.waiting(id)
        let started = landing.filter { landing in
            !items.contains { $0.id == landing.item.id }
                && !ChatTakenMessages.hasRow(landing.item.text, after: landing.floor, in: conversation.messages)
        }
        let checking = client.tuneFeed(id)?.checking == true
        context.waiting = started.map { ChatFeedWaiting(id: $0.item.id, text: $0.item.text, caption: ChatProvisionalTurn.receivedLine) }
            + items.enumerated().map { index, item in
                ChatFeedWaiting(
                    id: item.id, text: item.text, caption: ChatProvisionalTurn.receivedLine,
                    line: checking && index == 0 ? WatchmanPhoneText.finishingCheck : nil,
                    action: item.canTakeBack
                        ? .init(title: WatchmanPhoneText.takeBack) { [weak self] in self?.takeBack(item.id) } : nil
                )
            }
        if let key = context.provisional?.turn.clientKey, context.waiting.contains(where: { $0.id == ChatTakenMessages.turnID(key) }) {
            context.provisional = nil
        }
    }

    /// Take back under a waiting message. While the Mac is away nothing is asked: the line over the field says so.
    private func takeBack(_ turnID: String) {
        guard let center, let id = conversation.conversationID else { return }
        guard online else {
            center.drafts.setNotice(ChatText.waitingForHub(host), conversation: id)
            return
        }
        Task { await center.taken.takeBack(turnID, conversation: id) }
    }
}
