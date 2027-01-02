import Foundation

/// Which chat a help question goes to (quiet start spec §4.1). Pure.
package enum HelpChatChoice {
    /// The last help chat while it is still answering, or saw a message less than Chats' own window (2 hours) ago; else,
    /// or when it was deleted (nil) or archived, a new one (`.landing`).
    package static func decide(last: ChatLandingPolicy.LastConversation?, now: Date) -> ChatLandingPolicy.Decision {
        ChatLandingPolicy.decide(last: last, lastViewedAt: nil, now: now)
    }
}
