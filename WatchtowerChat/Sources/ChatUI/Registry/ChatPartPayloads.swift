import ChatWire
import Foundation
import WatchtowerChatText

// The payloads of the part kinds (Go `chatengine/parts.go`, pinned by `internal/chatengine/testdata/parts.json`), read
// with `ChatPart.decodePayload`. A payload that does not decode renders the part's fallback.

struct ChatTextPayload: Decodable, Equatable {
    let text: String
    let textCut: Bool
    /// Client-derived (`ChatMessageParts`), never sent: the reply is still being written and its live text stopped at
    /// the feed's cap, so the row says the rest comes when the answer ends.
    let stillWriting: Bool

    init(text: String, textCut: Bool = false, stillWriting: Bool = false) {
        self.text = text
        self.textCut = textCut
        self.stillWriting = stillWriting
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        text = try c.decodeIfPresent(String.self, forKey: .text) ?? ""
        textCut = try c.decodeIfPresent(Bool.self, forKey: .textCut) ?? false
        stillWriting = try c.decodeIfPresent(Bool.self, forKey: .stillWriting) ?? false
    }

    enum CodingKeys: String, CodingKey { case text, textCut, stillWriting }

    /// The part's payload as `decodePayload` reads it; nil when it carries none or does not decode. A payload of the
    /// usual shape (an object of `text`, `text_cut` and `still_writing`, each of its type) is read off directly,
    /// without the JSON round trip: a page of earlier messages reads sixty at once on the phone. Any other goes
    /// through the wire's coders.
    static func read(_ part: ChatPart) -> Self? {
        if case .object(let object)? = part.payload, let payload = direct(object) { return payload }
        return try? part.decodePayload(Self.self)
    }

    /// The usual shape read off directly; nil for any other.
    static func direct(_ object: [String: ChatJSONValue]) -> Self? {
        var text = ""
        var textCut = false
        var stillWriting = false
        for (key, value) in object {
            switch (key, value) {
            case ("text", .string(let value)): text = value
            case ("text_cut", .bool(let value)): textCut = value
            case ("still_writing", .bool(let value)): stillWriting = value
            default: return nil
            }
        }
        return Self(text: text, textCut: textCut, stillWriting: stillWriting)
    }
}

struct ChatStepsPayload: Decodable, Equatable {
    struct Step: Decodable, Equatable {
        let name: String
        /// `ok` on the wire: absent while the tool runs, then true or false.
        let outcome: ChatFeed.Step.Outcome
        let summary: String
        /// Set only for steps that carry their times (the Mac's embedded chats).
        let startedAt: Date?
        let endedAt: Date?
        let argsJSON: String?
        let isWaiting: Bool

        init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            name = try c.decode(String.self, forKey: .name)
            outcome = switch try c.decodeIfPresent(Bool.self, forKey: .ok) {
            case nil: .running
            case true?: .succeeded
            case false?: .failed
            }
            summary = try c.decodeIfPresent(String.self, forKey: .summary) ?? ""
            startedAt = try c.decodeIfPresent(Date.self, forKey: .startedAt)
            endedAt = try c.decodeIfPresent(Date.self, forKey: .endedAt)
            argsJSON = try c.decodeIfPresent(String.self, forKey: .argsJSON)
            isWaiting = try c.decodeIfPresent(Bool.self, forKey: .isWaiting) ?? false
        }

        enum CodingKeys: String, CodingKey {
            case name, ok, summary, startedAt, endedAt
            case argsJSON = "argsJson"
            case isWaiting = "waiting"
        }
    }

    let steps: [Step]
}

struct ChatSourcesPayload: Decodable, Equatable {
    let sources: [ChatFeed.Source]
}

struct ChatErrorPayload: Decodable, Equatable {
    let code: String?
    let message: String?
}

struct ChatRememberPayload: Decodable, Equatable {
    let rule: String
    /// The outcome an Inbox Tune turn recorded (`added`, `already_present`, `too_long`, …); absent in the main chat,
    /// where the mark means added.
    let outcome: String?
}

struct ChatKnowledgePayload: Decodable, Equatable {
    let kind: String
}

struct ChatPublishedLinkPayload: Decodable, Equatable {
    let title: String
    let url: String
}

struct ChatRoutingPayload: Decodable, Equatable {
    let mode: String
    let provider: String?
    let model: String?
    let actualProvider: String?
    let actualModel: String?
}

/// An artifact as the viewer shows it: the latest stored version when there is one, else the draft in the text.
public struct ChatArtifactContent: Equatable, Sendable, Identifiable {
    public let key: String
    public let kind: String
    public let title: String
    public let version: Int
    public let meta: [String: String]
    public let content: String
    public let contentCut: Bool
    /// The block's closing fence has arrived (a streaming reply holds a half-written one back).
    public let isComplete: Bool

    public var id: String { key }

    /// The artifact as the shared text helpers read it (the action table, the viewer's fields).
    public var draft: ArtifactDraft {
        ArtifactDraft(key: key, kind: kind, title: title, meta: meta, content: content, isComplete: isComplete)
    }

    public init(
        key: String,
        kind: String,
        title: String,
        version: Int = 1,
        meta: [String: String] = [:],
        content: String,
        contentCut: Bool = false,
        isComplete: Bool = true
    ) {
        self.key = key
        self.kind = kind
        self.title = title
        self.version = version
        self.meta = meta
        self.content = content
        self.contentCut = contentCut
        self.isComplete = isComplete
    }

    /// The draft from the text, over the stored version of the same key (the stored content wins: the feed caps a
    /// message's text, not the artifact row). A stored version is whole, so with its content the artifact is complete.
    public init(draft: ArtifactDraft, stored: ChatFeed.Artifact?) {
        let storedContent = stored?.content
        self.init(
            key: draft.key, kind: stored?.kind ?? draft.kind, title: stored?.title ?? draft.title,
            version: stored?.version ?? 1, meta: draft.meta, content: storedContent ?? draft.content,
            contentCut: stored?.contentCut ?? false, isComplete: storedContent != nil || draft.isComplete
        )
    }
}
