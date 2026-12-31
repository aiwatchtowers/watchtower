import Foundation

/// The `chat_feed` slice, record `chat_feed-<conversation id>` (iPhone chat
/// spec §4.6): one conversation the phone watches (`chat_feed_request`
/// open, 5 minutes, repeated every 60 s) or prefetched (2 minutes). It
/// holds the active branch's last 60 messages, the latest version of each
/// artifact and the actions of those turns, within 600 000 bytes: over the
/// cap the oldest messages go first (`hasMore`, "Load earlier messages"),
/// then artifact contents (`contentCut`, "Open on your Mac").
public struct ChatFeed: Decodable, Hashable, Sendable {
    public struct Routing: Hashable, Sendable, Codable {
        /// "auto" or "pinned".
        public let mode: String
        public let provider: String?
        public let model: String?

        public init(mode: String, provider: String? = nil, model: String? = nil) {
            self.mode = mode
            self.provider = provider
            self.model = model
        }
    }

    /// The turn running now, on the Mac ("desktop") or the hub ("hub").
    public struct Lease: Hashable, Sendable, Decodable {
        public let owner: String
        public let turnID: String
        /// The hub turn waits for a free session ("Waiting for a free slot").
        public let waitingSlot: Bool

        public init(owner: String, turnID: String, waitingSlot: Bool = false) {
            self.owner = owner
            self.turnID = turnID
            self.waitingSlot = waitingSlot
        }

        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            owner = try c.decode(String.self, forKey: .owner)
            turnID = try c.decodeIfPresent(String.self, forKey: .turnID) ?? ""
            waitingSlot = try c.decodeIfPresent(Bool.self, forKey: .waitingSlot) ?? false
        }

        enum CodingKeys: String, CodingKey {
            case owner
            case turnID = "turnId"
            case waitingSlot
        }
    }

    public struct Conversation: Hashable, Sendable, Decodable, Identifiable {
        public let id: Int64
        public let title: String
        public let project: ChatList.Project?
        public let routing: Routing
        public let actualProvider: String
        public let actualModel: String
        /// Why the chat runs where it runs (`quota_exhausted`, `required_capability_missing`, …); "" from an older
        /// daemon (no fallback, recovered or unsupported state then).
        public let routingReason: String
        /// The first Live Slack message's id (display only on the phone).
        public let liveSlackSince: Int64?
        public let lease: Lease?

        public init(
            id: Int64,
            title: String,
            project: ChatList.Project? = nil,
            routing: Routing = Routing(mode: "auto"),
            actualProvider: String = "",
            actualModel: String = "",
            routingReason: String = "",
            liveSlackSince: Int64? = nil,
            lease: Lease? = nil
        ) {
            self.id = id
            self.title = title
            self.project = project
            self.routing = routing
            self.actualProvider = actualProvider
            self.actualModel = actualModel
            self.routingReason = routingReason
            self.liveSlackSince = liveSlackSince
            self.lease = lease
        }

        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            id = try c.decode(Int64.self, forKey: .id)
            title = try c.decodeIfPresent(String.self, forKey: .title) ?? ""
            project = try c.decodeIfPresent(ChatList.Project.self, forKey: .project)
            routing = try c.decodeIfPresent(Routing.self, forKey: .routing) ?? Routing(mode: "auto")
            actualProvider = try c.decodeIfPresent(String.self, forKey: .actualProvider) ?? ""
            actualModel = try c.decodeIfPresent(String.self, forKey: .actualModel) ?? ""
            routingReason = try c.decodeIfPresent(String.self, forKey: .routingReason) ?? ""
            liveSlackSince = try c.decodeIfPresent(Int64.self, forKey: .liveSlackSince)
            lease = try c.decodeIfPresent(Lease.self, forKey: .lease)
        }

        enum CodingKeys: String, CodingKey {
            case id, title, project, routing, actualProvider, actualModel, routingReason, liveSlackSince, lease
        }
    }

    public struct Attachment: Hashable, Sendable, Codable, Identifiable {
        public let id: Int64
        public let name: String
        public let mime: String
        public let size: Int64

        public init(id: Int64, name: String, mime: String, size: Int64) {
            self.id = id
            self.name = name
            self.mime = mime
            self.size = size
        }
    }

    public struct Source: Hashable, Sendable, Decodable {
        public let kind: String
        public let title: String
        public let url: String?
        public let ref: String
        public let group: String?
        public let snippet: String?
        public let date: String?

        public init(
            kind: String,
            title: String,
            url: String? = nil,
            ref: String = "",
            group: String? = nil,
            snippet: String? = nil,
            date: String? = nil
        ) {
            self.kind = kind
            self.title = title
            self.url = url
            self.ref = ref
            self.group = group
            self.snippet = snippet
            self.date = date
        }

        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            kind = try c.decodeIfPresent(String.self, forKey: .kind) ?? ""
            title = try c.decodeIfPresent(String.self, forKey: .title) ?? ""
            url = try c.decodeIfPresent(String.self, forKey: .url)
            ref = try c.decodeIfPresent(String.self, forKey: .ref) ?? ""
            group = try c.decodeIfPresent(String.self, forKey: .group)
            snippet = try c.decodeIfPresent(String.self, forKey: .snippet)
            date = try c.decodeIfPresent(String.self, forKey: .date)
        }

        enum CodingKeys: String, CodingKey {
            case kind, title, url, ref, group, snippet, date
        }
    }

    /// One tool call of a turn.
    public struct Step: Hashable, Sendable, Decodable {
        /// The wire's `ok`: absent while the call runs, then true or false.
        public enum Outcome: Hashable, Sendable {
            case running, succeeded, failed
        }

        public let name: String
        public let outcome: Outcome
        public let summary: String
        public let sources: [Source]
        /// When the call started and ended — set by the Mac's embedded chats, whose steps carry their times (the
        /// "Worked for 12s" header); the engine's wire sends none.
        public let startedAt: Date?
        public let endedAt: Date?
        /// The call's arguments, and whether it waits for the owner's approval — also only from the Mac's embedded
        /// chats, whose step lines name the call from its arguments (`ChatUIStyle.stepLine`).
        public let argsJSON: String?
        public let isWaiting: Bool
        /// The verb of a call that is one plain `watchtower browser` command ("open", "read", …), and never another word
        /// of it. Nil for any other call, from an older engine and on the phone.
        public let browserVerb: String?

        public init(
            name: String,
            outcome: Outcome = .running,
            summary: String = "",
            sources: [Source] = [],
            startedAt: Date? = nil,
            endedAt: Date? = nil,
            argsJSON: String? = nil,
            isWaiting: Bool = false,
            browserVerb: String? = nil
        ) {
            self.name = name
            self.outcome = outcome
            self.summary = summary
            self.sources = sources
            self.startedAt = startedAt
            self.endedAt = endedAt
            self.argsJSON = argsJSON
            self.isWaiting = isWaiting
            self.browserVerb = browserVerb
        }

        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            name = try c.decode(String.self, forKey: .name)
            switch try c.decodeIfPresent(Bool.self, forKey: .ok) {
            case nil: outcome = .running
            case true?: outcome = .succeeded
            case false?: outcome = .failed
            }
            summary = try c.decodeIfPresent(String.self, forKey: .summary) ?? ""
            sources = try c.decodeIfPresent([Source].self, forKey: .sources) ?? []
            startedAt = try c.decodeIfPresent(Date.self, forKey: .startedAt)
            endedAt = try c.decodeIfPresent(Date.self, forKey: .endedAt)
            argsJSON = try c.decodeIfPresent(String.self, forKey: .argsJSON)
            isWaiting = try c.decodeIfPresent(Bool.self, forKey: .isWaiting) ?? false
            browserVerb = try c.decodeIfPresent(String.self, forKey: .browserVerb)
        }

        enum CodingKeys: String, CodingKey {
            case name, ok, summary, sources, startedAt, endedAt
            case argsJSON = "argsJson"
            case isWaiting = "waiting"
            case browserVerb = "browser"
        }
    }

    /// A message's place among its branch siblings, 1-based ("2/3").
    public struct Siblings: Hashable, Sendable, Decodable {
        public let index: Int
        public let count: Int
        /// The siblings' message ids in order, sent only when there are two or more: ‹ and › select the one before
        /// or after (`chat_branch_select`).
        public let ids: [Int64]

        public init(index: Int = 1, count: Int = 1, ids: [Int64] = []) {
            self.index = index
            self.count = count
            self.ids = ids
        }

        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            index = try c.decodeIfPresent(Int.self, forKey: .index) ?? 1
            count = try c.decodeIfPresent(Int.self, forKey: .count) ?? 1
            ids = try c.decodeIfPresent([Int64].self, forKey: .ids) ?? []
        }

        /// The sibling `step` places away (-1 = ‹, +1 = ›); nil at either end or without the ids.
        public func neighbour(_ step: Int) -> Int64? {
            let target = index - 1 + step
            guard ids.count == count, ids.indices.contains(target) else { return nil }
            return ids[target]
        }

        enum CodingKeys: String, CodingKey {
            case index, count, ids
        }
    }

    /// One message of the active branch (also `ChatPage`'s).
    public struct Message: Hashable, Sendable, Decodable, Identifiable {
        public let id: Int64
        /// "user" or "assistant".
        public let role: String
        /// Cap 40 000 characters; `textCut` marks a cut.
        public let text: String
        public let textCut: Bool
        /// "complete", "partial" or "error".
        public let status: String
        public let errorCode: String?
        public let errorMessage: String?
        public let createdAt: Date
        public let siblings: Siblings
        public let attachments: [Attachment]
        public let steps: [Step]
        /// The typed pieces with their fallbacks (unified chat spec §5.3); nil when a Mac one version behind sent
        /// none, then `resolvedParts` builds them from the flat fields above (D22).
        public let parts: [ChatPart]?
        /// The versions this answer made by editing a passage, at most 20; empty from an engine one version behind.
        public let editedArtifacts: [EditedArtifact]
        /// The helpers (short sub-agents) this answer started, oldest first, at most 50, and how many more there are.
        /// Empty on the phone and from an engine one version behind.
        public let helpers: [Helper]
        public let helpersMore: Int
        /// An owner message that waited too long for its turn: Watchman read it and did not act on it. False from an
        /// engine one version behind and in every other chat.
        public let readOnly: Bool
        /// The model picked for this owner message was gone when its turn started, and Auto answered.
        public let pickDropped: Bool

        public init(
            id: Int64,
            role: String,
            text: String,
            textCut: Bool = false,
            status: String = "complete",
            errorCode: String? = nil,
            errorMessage: String? = nil,
            createdAt: Date,
            siblings: Siblings = Siblings(),
            attachments: [Attachment] = [],
            steps: [Step] = [],
            parts: [ChatPart]? = nil,
            editedArtifacts: [EditedArtifact] = [],
            helpers: [Helper] = [],
            helpersMore: Int = 0,
            readOnly: Bool = false,
            pickDropped: Bool = false
        ) {
            self.readOnly = readOnly
            self.pickDropped = pickDropped
            self.id = id
            self.role = role
            self.text = text
            self.textCut = textCut
            self.status = status
            self.errorCode = errorCode
            self.errorMessage = errorMessage
            self.createdAt = createdAt
            self.siblings = siblings
            self.attachments = attachments
            self.steps = steps
            self.parts = parts
            self.editedArtifacts = editedArtifacts
            self.helpers = helpers
            self.helpersMore = helpersMore
        }

        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            id = try c.decode(Int64.self, forKey: .id)
            role = try c.decode(String.self, forKey: .role)
            text = try c.decodeIfPresent(String.self, forKey: .text) ?? ""
            textCut = try c.decodeIfPresent(Bool.self, forKey: .textCut) ?? false
            status = try c.decodeIfPresent(String.self, forKey: .status) ?? "complete"
            errorCode = try c.decodeIfPresent(String.self, forKey: .errorCode)
            errorMessage = try c.decodeIfPresent(String.self, forKey: .errorMessage)
            createdAt = try c.decode(Date.self, forKey: .createdAt)
            siblings = try c.decodeIfPresent(Siblings.self, forKey: .siblings) ?? Siblings()
            attachments = try c.decodeIfPresent([Attachment].self, forKey: .attachments) ?? []
            steps = try c.decodeIfPresent([Step].self, forKey: .steps) ?? []
            parts = try c.decodeIfPresent([ChatPart].self, forKey: .parts)
            editedArtifacts = try c.decodeIfPresent([EditedArtifact].self, forKey: .editedArtifacts) ?? []
            helpers = try c.decodeIfPresent([Helper].self, forKey: .helpers) ?? []
            helpersMore = try c.decodeIfPresent(Int.self, forKey: .helpersMore) ?? 0
            readOnly = try c.decodeIfPresent(Bool.self, forKey: .readOnly) ?? false
            pickDropped = try c.decodeIfPresent(Bool.self, forKey: .pickDropped) ?? false
        }

        enum CodingKeys: String, CodingKey {
            case id, role, text, textCut, status, errorCode, errorMessage, createdAt, siblings, attachments, steps, parts
            case editedArtifacts, helpers, helpersMore, readOnly, pickDropped
        }
    }

    /// An artifact an answer edited: the version it made and how many passages it changed (0 = only the title or
    /// the attributes).
    public struct EditedArtifact: Hashable, Sendable, Decodable {
        public let key: String
        public let kind: String
        public let title: String
        public let version: Int
        public let passages: Int

        public init(key: String, kind: String, title: String, version: Int, passages: Int) {
            self.key = key
            self.kind = kind
            self.title = title
            self.version = version
            self.passages = passages
        }
    }

    /// The latest version of one artifact key; `content` is nil when the
    /// feed cap cut it (`contentCut`: open it on the Mac).
    public struct Artifact: Hashable, Sendable, Decodable {
        public let key: String
        public let kind: String
        public let title: String
        public let version: Int
        public let content: String?
        public let contentCut: Bool

        public init(key: String, kind: String, title: String, version: Int, content: String?, contentCut: Bool = false) {
            self.key = key
            self.kind = kind
            self.title = title
            self.version = version
            self.content = content
            self.contentCut = contentCut
        }

        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            key = try c.decode(String.self, forKey: .key)
            kind = try c.decodeIfPresent(String.self, forKey: .kind) ?? ""
            title = try c.decodeIfPresent(String.self, forKey: .title) ?? ""
            version = try c.decodeIfPresent(Int.self, forKey: .version) ?? 1
            content = try c.decodeIfPresent(String.self, forKey: .content)
            contentCut = try c.decodeIfPresent(Bool.self, forKey: .contentCut) ?? false
        }

        enum CodingKeys: String, CodingKey {
            case key, kind, title, version, content, contentCut
        }
    }

    /// An agent action of a turn shown: a pending one is answered with
    /// `chat_action_answer` and `argsSHA256` (the args shown).
    public struct Action: Hashable, Sendable, Decodable, Identifiable {
        public let id: Int64
        public let tool: String
        public let title: String
        /// Indented args, cap 4000 characters.
        public let argsDisplay: String
        public let argsSHA256: String
        public let status: String
        public let reason: String?
        /// The approval card's fields (`ChatApprovalPayload`), absent from an engine one version behind.
        public let external: Bool
        public let error: String
        public let result: [String: String]
        public let turnID: String
        public let argsComplete: Bool
        /// When the owner dismissed a session call whose outcome is unknown; "" while not dismissed or from an
        /// engine one version behind (mobile Inbox spec §12.9).
        public let dismissedAt: String
        /// The tool's neutral class from the harness registry ("connector_call"); nil when the engine sent none (a
        /// tool with no class, or an engine one version behind).
        public let toolClass: String?
        /// The chat surface that proposed the row; "" from an engine one version behind.
        public let surface: String
        /// An artifact edit still applying 10 minutes after its decision: its writer is gone. False from an engine
        /// one version behind.
        public let interrupted: Bool
        /// What became of the line an applied `watchman_agent_line` queued ("delivered 12:31"), shown in place of the
        /// status word; "" for every other tool, for a line whose row is gone and from an engine one version behind.
        public let stateText: String
        /// The kind of `stateText`: "waiting", "done" or "failed" (`ChatAgentAction.LineKind`); "" with no text.
        public let stateKind: String

        public init(
            id: Int64,
            tool: String,
            title: String,
            argsDisplay: String,
            argsSHA256: String,
            status: String,
            reason: String? = nil,
            external: Bool = false,
            error: String = "",
            result: [String: String] = [:],
            turnID: String = "",
            argsComplete: Bool = false,
            dismissedAt: String = "",
            toolClass: String? = nil,
            surface: String = "",
            interrupted: Bool = false,
            stateText: String = "",
            stateKind: String = ""
        ) {
            self.id = id
            self.tool = tool
            self.title = title
            self.argsDisplay = argsDisplay
            self.argsSHA256 = argsSHA256
            self.status = status
            self.reason = reason
            self.external = external
            self.error = error
            self.result = result
            self.turnID = turnID
            self.argsComplete = argsComplete
            self.dismissedAt = dismissedAt
            self.toolClass = toolClass
            self.surface = surface
            self.interrupted = interrupted
            self.stateText = stateText
            self.stateKind = stateKind
        }

        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            id = try c.decode(Int64.self, forKey: .id)
            tool = try c.decode(String.self, forKey: .tool)
            title = try c.decodeIfPresent(String.self, forKey: .title) ?? ""
            argsDisplay = try c.decodeIfPresent(String.self, forKey: .argsDisplay) ?? ""
            argsSHA256 = try c.decodeIfPresent(String.self, forKey: .argsSHA256) ?? ""
            status = try c.decode(String.self, forKey: .status)
            reason = try c.decodeIfPresent(String.self, forKey: .reason)
            external = try c.decodeIfPresent(Bool.self, forKey: .external) ?? false
            error = try c.decodeIfPresent(String.self, forKey: .error) ?? ""
            result = try c.decodeIfPresent([String: String].self, forKey: .result) ?? [:]
            turnID = try c.decodeIfPresent(String.self, forKey: .turnID) ?? ""
            argsComplete = try c.decodeIfPresent(Bool.self, forKey: .argsComplete) ?? false
            dismissedAt = try c.decodeIfPresent(String.self, forKey: .dismissedAt) ?? ""
            toolClass = try c.decodeIfPresent(String.self, forKey: .toolClass)
            surface = try c.decodeIfPresent(String.self, forKey: .surface) ?? ""
            interrupted = try c.decodeIfPresent(Bool.self, forKey: .interrupted) ?? false
            stateText = try c.decodeIfPresent(String.self, forKey: .stateText) ?? ""
            stateKind = try c.decodeIfPresent(String.self, forKey: .stateKind) ?? ""
        }

        // convertFromSnakeCase maps "args_sha256" -> "argsSha256", "turn_id" -> "turnId".
        enum CodingKeys: String, CodingKey {
            case id, tool, title, argsDisplay
            case argsSHA256 = "argsSha256"
            case status, reason, external, error, result, argsComplete, dismissedAt, toolClass, surface, interrupted
            case stateText, stateKind
            case turnID = "turnId"
        }
    }

    public let conversation: Conversation
    /// Oldest first.
    public let messages: [Message]
    /// Older messages exist: `chat_page` loads them.
    public let hasMore: Bool
    public let artifacts: [Artifact]
    public let actions: [Action]

    public init(
        conversation: Conversation,
        messages: [Message],
        hasMore: Bool = false,
        artifacts: [Artifact] = [],
        actions: [Action] = []
    ) {
        self.conversation = conversation
        self.messages = messages
        self.hasMore = hasMore
        self.artifacts = artifacts
        self.actions = actions
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        conversation = try c.decode(Conversation.self, forKey: .conversation)
        messages = try c.decodeIfPresent([Message].self, forKey: .messages) ?? []
        hasMore = try c.decodeIfPresent(Bool.self, forKey: .hasMore) ?? false
        artifacts = try c.decodeIfPresent([Artifact].self, forKey: .artifacts) ?? []
        actions = try c.decodeIfPresent([Action].self, forKey: .actions) ?? []
    }

    enum CodingKeys: String, CodingKey {
        case conversation, messages, hasMore, artifacts, actions
    }
}

extension ChatFeed {
    /// One helper of an answer. Its description, action and error are the model's words: show them as plain text.
    public struct Helper: Hashable, Sendable, Decodable, Identifiable {
        public let id: Int64
        /// The call id of the answer's `Agent` step that started it.
        public let toolID: String
        /// The place of that step in the message's `steps`, from 0; nil when the message does not hold it, or from an
        /// engine one version behind.
        public let step: Int?
        public let type: String
        public let description: String
        /// "running", "done", "failed" or "stopped".
        public let status: String
        public let startedAt: Date
        public let endedAt: Date?
        /// The label of the step it is at; "" between steps.
        public let action: String
        public let steps: Int
        /// Changes whenever `chat_helper` would answer something new.
        public let rev: String
        public let error: String

        public init(
            id: Int64,
            toolID: String,
            step: Int? = nil,
            type: String = "Helper",
            description: String = "",
            status: String,
            startedAt: Date,
            endedAt: Date? = nil,
            action: String = "",
            steps: Int = 0,
            rev: String = "",
            error: String = ""
        ) {
            self.id = id
            self.toolID = toolID
            self.step = step
            self.type = type
            self.description = description
            self.status = status
            self.startedAt = startedAt
            self.endedAt = endedAt
            self.action = action
            self.steps = steps
            self.rev = rev
            self.error = error
        }

        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            id = try c.decode(Int64.self, forKey: .id)
            toolID = try c.decodeIfPresent(String.self, forKey: .toolID) ?? ""
            step = try c.decodeIfPresent(Int.self, forKey: .step)
            type = try c.decodeIfPresent(String.self, forKey: .type) ?? ""
            description = try c.decodeIfPresent(String.self, forKey: .description) ?? ""
            status = try c.decode(String.self, forKey: .status)
            startedAt = try c.decode(Date.self, forKey: .startedAt)
            endedAt = try c.decodeIfPresent(Date.self, forKey: .endedAt)
            action = try c.decodeIfPresent(String.self, forKey: .action) ?? ""
            steps = try c.decodeIfPresent(Int.self, forKey: .steps) ?? 0
            rev = try c.decodeIfPresent(String.self, forKey: .rev) ?? ""
            error = try c.decodeIfPresent(String.self, forKey: .error) ?? ""
        }

        enum CodingKeys: String, CodingKey {
            case id, step, type, description, status, startedAt, endedAt, action, steps, rev, error
            case toolID = "toolId"
        }
    }
}

/// `chat_helper`'s result: the helper as it is now and up to 200 of its events, by `seq`.
public struct ChatHelperPage: Hashable, Sendable, Decodable {
    /// One text or tool step. A page replaces the events already held, by `seq`.
    public struct Event: Hashable, Sendable, Decodable {
        public let seq: Int64
        /// "text" or "tool".
        public let kind: String
        public let text: String
        public let name: String
        /// A tool step's arguments, as `ChatFeed.Step.argsJSON`.
        public let argsJSON: String?
        /// Nil while the step runs, and for a step closed without a result, which can still come.
        public let ok: Bool? // swiftlint:disable:this discouraged_optional_boolean
        public let isWaiting: Bool
        public let summary: String
        public let sources: [ChatFeed.Source]
        public let startedAt: Date
        /// Nil for a text, and for a step still open. In a helper that is not "running" an open step never finished; do
        /// not show it as running. A step that has ended can still change: `ChatOperation.chatHelper` has the rule.
        public let endedAt: Date?

        public init(
            seq: Int64,
            kind: String,
            text: String = "",
            name: String = "",
            argsJSON: String? = nil,
            ok: Bool? = nil, // swiftlint:disable:this discouraged_optional_boolean
            isWaiting: Bool = false,
            summary: String = "",
            sources: [ChatFeed.Source] = [],
            startedAt: Date,
            endedAt: Date? = nil
        ) {
            self.seq = seq
            self.kind = kind
            self.text = text
            self.name = name
            self.argsJSON = argsJSON
            self.ok = ok
            self.isWaiting = isWaiting
            self.summary = summary
            self.sources = sources
            self.startedAt = startedAt
            self.endedAt = endedAt
        }

        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            seq = try c.decode(Int64.self, forKey: .seq)
            kind = try c.decode(String.self, forKey: .kind)
            text = try c.decodeIfPresent(String.self, forKey: .text) ?? ""
            name = try c.decodeIfPresent(String.self, forKey: .name) ?? ""
            argsJSON = try c.decodeIfPresent(ChatJSONValue.self, forKey: .args).map { args in
                let encoder = JSONEncoder()
                encoder.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
                return String(bytes: try encoder.encode(args), encoding: .utf8) ?? "{}"
            }
            ok = try c.decodeIfPresent(Bool.self, forKey: .ok)
            isWaiting = try c.decodeIfPresent(Bool.self, forKey: .isWaiting) ?? false
            summary = try c.decodeIfPresent(String.self, forKey: .summary) ?? ""
            sources = try c.decodeIfPresent([ChatFeed.Source].self, forKey: .sources) ?? []
            startedAt = try c.decode(Date.self, forKey: .startedAt)
            endedAt = try c.decodeIfPresent(Date.self, forKey: .endedAt)
        }

        enum CodingKeys: String, CodingKey {
            case seq, kind, text, name, args, ok, summary, sources, startedAt, endedAt
            case isWaiting = "waiting"
        }
    }

    public let task: String
    /// "running", "done", "failed" or "stopped".
    public let status: String
    public let result: String
    public let error: String
    /// How many events past the helper's limit were not kept.
    public let dropped: Int
    public let events: [Event]
    /// The `afterSeq` of the next page.
    public let nextSeq: Int64
    public let hasMore: Bool

    public init(
        task: String,
        status: String,
        result: String = "",
        error: String = "",
        dropped: Int = 0,
        events: [Event] = [],
        nextSeq: Int64,
        hasMore: Bool = false
    ) {
        self.task = task
        self.status = status
        self.result = result
        self.error = error
        self.dropped = dropped
        self.events = events
        self.nextSeq = nextSeq
        self.hasMore = hasMore
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        task = try c.decodeIfPresent(String.self, forKey: .task) ?? ""
        status = try c.decode(String.self, forKey: .status)
        result = try c.decodeIfPresent(String.self, forKey: .result) ?? ""
        error = try c.decodeIfPresent(String.self, forKey: .error) ?? ""
        dropped = try c.decodeIfPresent(Int.self, forKey: .dropped) ?? 0
        events = try c.decodeIfPresent([Event].self, forKey: .events) ?? []
        nextSeq = try c.decode(Int64.self, forKey: .nextSeq)
        hasMore = try c.decodeIfPresent(Bool.self, forKey: .hasMore) ?? false
    }

    enum CodingKeys: String, CodingKey {
        case task, status, result, error, dropped, events, nextSeq, hasMore
    }
}
