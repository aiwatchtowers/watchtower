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
    /// It holds files a shell staged itself (the phone's pills; a queued message's frozen set): content, like
    /// `attachments`.
    public var hasShellFiles: Bool
    /// How many of those are the message's own frozen set, put back ahead of the shell's staged files when it returns
    /// (a queued message; 0 for a field): the shell tells files staged since from its own.
    public var frozenFileCount: Int
    /// The keys of those frozen sets (`ChatShellFiles.key`): the shell finds exactly the files each put back, also when
    /// one was already gone and put back none.
    public var frozenFileKeys: [String]
    /// The `client_key` of a send the engine may have taken, while the draft is exactly that message: a Send of it
    /// (in any composer that absorbs it into an empty field) repeats the key, never starting a second turn.
    public var clientKey: String?

    public init(
        text: String = "",
        quotes: [ChatQuoteDraft] = [],
        attachments: [ChatComposerAttachment] = [],
        mentions: [ChatCompose.Mention] = [],
        skill: String? = nil,
        hasShellFiles: Bool = false,
        frozenFileCount: Int = 0,
        frozenFileKeys: [String] = [],
        clientKey: String? = nil
    ) {
        self.text = text
        self.quotes = quotes
        self.attachments = attachments
        self.mentions = mentions
        self.skill = skill
        self.hasShellFiles = hasShellFiles
        self.frozenFileCount = frozenFileCount
        self.frozenFileKeys = frozenFileKeys
        self.clientKey = clientKey
    }

    public var isEmpty: Bool {
        text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty && quotes.isEmpty && attachments.isEmpty
            && !hasShellFiles
    }

    /// This draft ahead of `later`: texts joined by a blank line (empty ones left out), quotes, files and mentions in
    /// order (a mention once), either one's shell files, and `later`'s skill when it has one; the key of the one that is
    /// not empty, while the merged skill is still its own (another skill makes it a new message).
    public func followed(by later: Self) -> Self {
        let texts = [text, later.text].filter { !$0.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty }
        var seen = Set<String>()
        let mergedSkill = later.skill ?? skill
        // A key belongs to one message: it survives only beside an empty draft that adds no other skill.
        let keyed: Self? = later.isEmpty ? self : isEmpty ? later : nil
        return Self(
            text: texts.joined(separator: "\n\n"),
            quotes: quotes + later.quotes,
            attachments: attachments + later.attachments,
            mentions: (mentions + later.mentions).filter { seen.insert("\($0.kind):\($0.id)").inserted },
            skill: mergedSkill,
            hasShellFiles: hasShellFiles || later.hasShellFiles,
            frozenFileCount: frozenFileCount + later.frozenFileCount,
            frozenFileKeys: frozenFileKeys + later.frozenFileKeys,
            clientKey: keyed.flatMap { $0.skill == mergedSkill ? $0.clientKey : nil }
        )
    }

    /// This draft without `sent`, a message of it the engine applied after its chat was left: the sent text while the
    /// draft still starts with it (what was typed after stays), its quotes while they lead, its files, its mentions,
    /// its skill while it is still the one picked (a newer pick stays), and its key. A `sent` with no text leaves the
    /// text as it is (not even trimmed).
    public func removing(_ sent: Self) -> Self {
        var rest = self
        if !sent.text.isEmpty { rest.text = ChatComposerModel.remainder(of: text, after: sent.text) }
        if quotes.starts(with: sent.quotes) { rest.quotes = Array(quotes.dropFirst(sent.quotes.count)) }
        let files = Set(sent.attachments.map(\.id))
        rest.attachments = attachments.filter { !files.contains($0.id) }
        rest.mentions = mentions.filter { !sent.mentions.contains($0) }
        if sent.skill != nil, skill == sent.skill { rest.skill = nil }
        if sent.clientKey != nil, clientKey == sent.clientKey { rest.clientKey = nil }
        return rest
    }
}

/// Files a shell staged itself (the phone's pills, uploaded by its client), frozen into a queued message: the key the
/// queued turn names them by (`ChatTurnDraft.frozenFilesKey`) and their names for its row.
public struct ChatShellFiles: Equatable, Sendable {
    public let key: String
    public let names: [String]

    public init(key: String, names: [String]) {
        self.key = key
        self.names = names
    }
}

/// How a composer hands a shell's staged files to a queued message: `freeze` takes the staged files out of the
/// shell's draft (nil: none), `restore` puts frozen ones back ahead of the staged ones, `discard` drops them.
public struct ChatShellFileHooks {
    public let freeze: @MainActor () -> ChatShellFiles?
    public let restore: @MainActor (String) -> Void
    public let discard: @MainActor (String) -> Void

    public init(
        freeze: @escaping @MainActor () -> ChatShellFiles?,
        restore: @escaping @MainActor (String) -> Void,
        discard: @escaping @MainActor (String) -> Void
    ) {
        self.freeze = freeze
        self.restore = restore
        self.discard = discard
    }
}
