import ChatWire
import WatchtowerChatText

/// What a composer's field holds, whole: the text, the quote batch, the attached files, the `@` mentions and the `/`
/// skill. A shell keeps it as a chat's draft while another chat is on screen, and a queued message comes back as one.
public struct ChatComposerDraft: Equatable {
    public var text: String
    public var quotes: [ChatQuoteDraft]
    public var attachments: [ChatComposerAttachment]
    public var mentions: [ChatCompose.Mention]
    public var skill: String?

    public init(
        text: String = "",
        quotes: [ChatQuoteDraft] = [],
        attachments: [ChatComposerAttachment] = [],
        mentions: [ChatCompose.Mention] = [],
        skill: String? = nil
    ) {
        self.text = text
        self.quotes = quotes
        self.attachments = attachments
        self.mentions = mentions
        self.skill = skill
    }

    public var isEmpty: Bool {
        text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty && quotes.isEmpty && attachments.isEmpty
    }

    /// This draft ahead of `later`: texts joined by a blank line (empty ones left out), quotes, files and mentions in
    /// order (a mention once), and `later`'s skill when it has one.
    public func followed(by later: ChatComposerDraft) -> ChatComposerDraft {
        let texts = [text, later.text].filter { !$0.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty }
        var seen = Set<String>()
        return ChatComposerDraft(
            text: texts.joined(separator: "\n\n"),
            quotes: quotes + later.quotes,
            attachments: attachments + later.attachments,
            mentions: (mentions + later.mentions).filter { seen.insert("\($0.kind):\($0.id)").inserted },
            skill: later.skill ?? skill
        )
    }
}
