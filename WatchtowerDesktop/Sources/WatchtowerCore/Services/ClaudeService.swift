import Foundation

/// One event of an embedded chat's turn. `WatchtowerAIService` runs
/// `ai query --events v2` and yields `.text` (append), `.toolStart`/`.toolEnd`
/// (a tool call as a step), `.usage`, `.routing`, `.failure` and `.done`;
/// `.turnComplete`, `.reset`, `.sessionID` and `.error` are the v1 shapes a
/// test double may still yield, and every consumer still folds them.
package enum StreamEvent {
    case text(String)         // streaming delta (append)
    case turnComplete(String) // full turn text (replace — only last turn shown)
    case reset                // a tool call interrupted the turn: discard the
                              // text shown so far (pre-tool preamble) and rebuild
                              // the visible answer from the deltas that follow
    case sessionID(String)
    case error(String)        // the provider's own error text (`ai query` v1
                              // `error` line, which exits 0)
    case failure(ChatSessionError)
    case routing(provider: String, model: String, metadata: ChatRoutingMetadata?)
    case toolStart(ChatToolStart)
    case toolEnd(ChatToolEnd)
    case usage(ChatUsage)
    /// `ai query --persist`: the turn's rows are on disk (no owner row: nil).
    case started(ownerID: Int64?, assistantID: Int64)
    /// `ai query --persist`: a write of the turn's reply failed (`save_error`);
    /// Go's sentence ("Couldn't save the reply: …"), shown as is.
    case saveError(String)
    case done

    /// The pre-`.error` fold: an error line as visible `[Error] …` text. Kept
    /// for the chats not yet on `EmbeddedChatEngine`, so they render exactly
    /// what they did before the case existed.
    package var foldingErrorIntoText: Self {
        if case .error(let message) = self { return .text("[Error] \(message)") }
        if case .failure(let failure) = self { return .text("[Error] \(failure.message)") }
        return self
    }
}

/// `ai query --persist` (mobile Inbox spec §8): the turn's own process
/// saves an embedded chat's turn — its owner row (`ownerText`, nil for a
/// follow-up), the reply's rows and their end.
package struct ChatQueryPersist: Equatable, Sendable {
    package let conversationID: Int64
    package let turnID: String
    package let ownerText: String?
    /// `--compose <surface>`: the CLI builds the turn's prompts
    /// (`ChatSurfaceSpec.compose`); nil for every other surface.
    package let compose: String?
    /// `--expect-reply <id>` (with `compose`): the reply a Retry reruns; the
    /// CLI refuses the turn (reason `stale_retry`, nothing written) when a
    /// newer reply is in the conversation once it holds the turn lock.
    package let expectReply: Int64?
    /// The surface's flags after `--compose` (`ChatSurfaceSpec.composeArgs`).
    package let composeArgs: [String]
    /// `--attachment <id>` per id: the draft's pending files the turn links to
    /// its owner message (only ids on argv, CHAT-04); empty adds no flag.
    package let attachmentIDs: [Int64]
    /// `--edit <id>` (with `compose`, a Watchman goal chat, #3014 D4b): the owner message this turn replaces with
    /// `ownerText` (on stdin, never argv); the CLI refuses an id off the active path (`stale_retry`, nothing written).
    package let edit: Int64?
    /// `--regenerate <id>` (with `compose`): the reply this turn replaces with a new one under the same owner, no
    /// `ownerText`. `edit`, `regenerate` and `expectReply` are mutually exclusive (the CLI refuses two).
    package let regenerate: Int64?

    package init(
        conversationID: Int64,
        turnID: String,
        ownerText: String?,
        compose: String? = nil,
        expectReply: Int64? = nil,
        composeArgs: [String] = [],
        attachmentIDs: [Int64] = [],
        edit: Int64? = nil,
        regenerate: Int64? = nil
    ) {
        self.conversationID = conversationID
        self.turnID = turnID
        self.ownerText = ownerText
        self.compose = compose
        self.expectReply = expectReply
        self.composeArgs = composeArgs
        self.attachmentIDs = attachmentIDs
        self.edit = edit
        self.regenerate = regenerate
    }
}

package protocol AIServiceProtocol: Sendable {
    func stream(
        prompt: String,
        systemPrompt: String?,
        sessionID: String?,
        dbPath: String?,
        model: String?,
        provider: String?,
        toolMode: ChatToolMode?
    ) -> AsyncThrowingStream<StreamEvent, Error>

    /// The same run with `readFolder` set: `ai query --read-folder`, which
    /// checks the folder is a workbench (spec 2026-10-02 §9.1). No provider
    /// reads files in it yet (rulings R42/R44): Claude runs as without the
    /// flag and Codex only turns web search off. Only `WatchtowerAIService`
    /// runs it; a test double that does not model it falls back to the run
    /// without a folder. `ownerInstructions` is the bare `--owner-instructions`
    /// flag (the CLI adds the owner's chat instructions to the system prompt;
    /// it carries no content). `purpose` is `--purpose`, the usage ledger's
    /// tag for the run's calls (nil = none). `readFolderAskID` is
    /// `--read-folder-ask N`: the CLI reads the folder review ask N's reviewer
    /// read; `readFolderRoundID` is `--read-folder-round N`: the folder diff
    /// review round N was taken from (at most one of the three folder flags).
    func stream( // swiftlint:disable:this function_parameter_count
        prompt: String,
        systemPrompt: String?,
        sessionID: String?,
        dbPath: String?,
        model: String?,
        provider: String?,
        toolMode: ChatToolMode?,
        readFolder: String?,
        ownerInstructions: Bool,
        purpose: String?,
        readFolderAskID: Int64?,
        readFolderRoundID: Int64?
    ) -> AsyncThrowingStream<StreamEvent, Error>

    /// The same run saving its turn (`--persist`); its first event is
    /// `.started`. A double that does not model it runs without it (an
    /// engine then fails the turn: nothing was saved).
    func stream( // swiftlint:disable:this function_parameter_count
        prompt: String,
        systemPrompt: String?,
        dbPath: String?,
        model: String?,
        provider: String?,
        toolMode: ChatToolMode?,
        readFolder: String?,
        ownerInstructions: Bool,
        purpose: String?,
        readFolderAskID: Int64?,
        readFolderRoundID: Int64?,
        persist: ChatQueryPersist
    ) -> AsyncThrowingStream<StreamEvent, Error>

    /// A connect assistant turn (agent connect spec §5.2): `connectArgs` are
    /// the `--tools connect` flags, `extraEnvironment` is merged over the
    /// child's environment for this run only (the run's socket and token,
    /// never argv). A double that does not model it fails the turn: a connect
    /// turn never runs without its tools.
    func stream(
        prompt: String,
        systemPrompt: String?,
        dbPath: String?,
        model: String?,
        provider: String?,
        connectArgs: [String],
        extraEnvironment: [String: String]
    ) -> AsyncThrowingStream<StreamEvent, Error>

    /// This service for one turn whose `prompt` holds earlier answers of a
    /// local model while a source is kept on this Mac. The CLI sends that
    /// prompt only to a model it has confirmed to run here, else `elsewhere`.
    func withPrompt(elsewhere: String) -> any AIServiceProtocol
}

extension AIServiceProtocol {
    /// A double that sends nothing anywhere has no use for the second prompt.
    package func withPrompt(elsewhere: String) -> any AIServiceProtocol { self }

    package func stream(
        prompt: String,
        systemPrompt: String?,
        dbPath: String?,
        model: String?,
        provider: String?,
        connectArgs: [String],
        extraEnvironment: [String: String]
    ) -> AsyncThrowingStream<StreamEvent, Error> {
        AsyncThrowingStream { $0.finish(throwing: WatchtowerAIError.launchFailed("this AI service runs no connect turns")) }
    }

    package func stream( // swiftlint:disable:this function_parameter_count
        prompt: String,
        systemPrompt: String?,
        dbPath: String?,
        model: String?,
        provider: String?,
        toolMode: ChatToolMode?,
        readFolder: String?,
        ownerInstructions: Bool,
        purpose: String?,
        readFolderAskID: Int64?,
        readFolderRoundID: Int64?,
        persist: ChatQueryPersist
    ) -> AsyncThrowingStream<StreamEvent, Error> {
        stream(prompt: prompt, systemPrompt: systemPrompt, sessionID: nil, dbPath: dbPath, model: model,
               provider: provider, toolMode: toolMode, readFolder: readFolder, ownerInstructions: ownerInstructions,
               purpose: purpose, readFolderAskID: readFolderAskID, readFolderRoundID: readFolderRoundID)
    }

    package func stream(
        prompt: String,
        systemPrompt: String?,
        sessionID: String?,
        dbPath: String?,
        model: String?,
        provider: String?,
        toolMode: ChatToolMode?,
        readFolder: String?
    ) -> AsyncThrowingStream<StreamEvent, Error> {
        stream(
            prompt: prompt,
            systemPrompt: systemPrompt,
            sessionID: sessionID,
            dbPath: dbPath,
            model: model,
            provider: provider,
            toolMode: toolMode,
            readFolder: readFolder,
            ownerInstructions: false,
            purpose: nil,
            readFolderAskID: nil,
            readFolderRoundID: nil
        )
    }

    /// A double that models none of these flags runs without them.
    package func stream( // swiftlint:disable:this function_parameter_count
        prompt: String,
        systemPrompt: String?,
        sessionID: String?,
        dbPath: String?,
        model: String?,
        provider: String?,
        toolMode: ChatToolMode?,
        readFolder: String?,
        ownerInstructions: Bool,
        purpose: String?,
        readFolderAskID: Int64?,
        readFolderRoundID: Int64?
    ) -> AsyncThrowingStream<StreamEvent, Error> {
        stream(
            prompt: prompt,
            systemPrompt: systemPrompt,
            sessionID: sessionID,
            dbPath: dbPath,
            model: model,
            provider: provider,
            toolMode: toolMode
        )
    }

    package func stream(
        prompt: String,
        systemPrompt: String?,
        sessionID: String?,
        dbPath: String?
    ) -> AsyncThrowingStream<StreamEvent, Error> {
        stream(
            prompt: prompt,
            systemPrompt: systemPrompt,
            sessionID: sessionID,
            dbPath: dbPath,
            model: nil,
            provider: nil,
            toolMode: nil
        )
    }

    package func stream(
        prompt: String,
        systemPrompt: String?,
        sessionID: String?,
        dbPath: String?,
        model: String?
    ) -> AsyncThrowingStream<StreamEvent, Error> {
        stream(
            prompt: prompt,
            systemPrompt: systemPrompt,
            sessionID: sessionID,
            dbPath: dbPath,
            model: model,
            provider: nil,
            toolMode: nil
        )
    }

    /// Variant used by call sites that need to pin both the model and the
    /// backend provider (e.g. the main chat's provider picker) without
    /// touching every other call site's overload.
    package func stream(
        prompt: String,
        systemPrompt: String?,
        sessionID: String?,
        dbPath: String?,
        model: String?,
        provider: String?
    ) -> AsyncThrowingStream<StreamEvent, Error> {
        stream(
            prompt: prompt,
            systemPrompt: systemPrompt,
            sessionID: sessionID,
            dbPath: dbPath,
            model: model,
            provider: provider,
            toolMode: nil
        )
    }

    package func stream(
        prompt: String,
        systemPrompt: String?,
        sessionID: String?,
        dbPath: String?,
        toolMode: ChatToolMode?
    ) -> AsyncThrowingStream<StreamEvent, Error> {
        stream(
            prompt: prompt,
            systemPrompt: systemPrompt,
            sessionID: sessionID,
            dbPath: dbPath,
            model: nil,
            provider: nil,
            toolMode: toolMode
        )
    }
}
