import Foundation

/// What the notification extension sets on a notification for an opened `WorkAlertPayload`: the fields the extension
/// copies onto its mutable content. Pure, so it is tested outside the extension.
public struct WorkAlertContent: Equatable, Sendable {
    /// The `userInfo` keys: the app's tap routing and Notification Center sweep read them back.
    public enum Key {
        public static let hub = "wt_hub"
        public static let event = "wt_event"
        public static let key = "wt_key"
        public static let session = "wt_session"
        public static let ask = "wt_ask"
        public static let conversation = "wt_conversation"
        /// A notice's deeplink (`tab:calendar`, …), for the app to open the screen it names.
        public static let deeplink = "wt_deeplink"
    }

    public let title: String
    public let body: String
    /// Notifications of one session group together; an alert with no session groups by its workbench; a notice groups
    /// by its kind's category.
    public let threadID: String
    /// String-only, for the app to route a tap: hub, event, key, and the ids the event has.
    public let userInfo: [String: String]

    public init(payload: WorkAlertPayload, hubID: String) {
        title = payload.title
        body = payload.body
        if payload.event == .notice {
            threadID = "notice-\(payload.category ?? "other")"
        } else if let conversation = payload.conversationID {
            threadID = "chat-\(conversation)"
        } else {
            threadID = payload.sessionID.map { "session-\($0)" } ?? "workbench-\(payload.workbenchID)"
        }
        var info = [Key.hub: hubID, Key.event: payload.event.rawValue, Key.key: payload.key]
        if let session = payload.sessionID { info[Key.session] = String(session) }
        if let ask = payload.askID { info[Key.ask] = String(ask) }
        if let conversation = payload.conversationID { info[Key.conversation] = String(conversation) }
        if let deeplink = payload.deeplink { info[Key.deeplink] = deeplink }
        userInfo = info
    }
}
