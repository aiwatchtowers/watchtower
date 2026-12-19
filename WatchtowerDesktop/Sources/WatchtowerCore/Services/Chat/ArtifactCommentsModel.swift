import Foundation
import GRDB
import Observation

/// The comments of one artifact panel (conversation, key): the current
/// version's text they anchor on, their place on the visible branch, and the
/// owner's writes. Owned by `ArtifactPanelModel`, so it lives as long as the
/// panel. It never sends anything (CHAT-05): it only hands out the composed
/// message (`outgoing()`); the chat sends it as the owner's own turn.
///
/// A comment's place is worked out on every read (`ArtifactCommentReanchor`)
/// and never written. The owner's writes go through the engine
/// (`ChatArtifactWriting`), one after another; a sync asked for while one
/// waits runs once it landed, so the list never shows a row an earlier write
/// already changed.
@MainActor @Observable
package final class ArtifactCommentsModel {
    package let conversationID: Int64
    package let key: String
    /// The comments made on a version of the visible branch; one made on another answer's version is left out.
    package private(set) var comments: [ArtifactComment] = []
    /// The current version, which new comments go on; nil = none yet.
    package var artifact: ChatArtifact? { versions.last }
    package private(set) var rendered: RenderedDocument?
    /// Comment id → its range (UTF-16) in `rendered.text`.
    package private(set) var ranges: [Int64: NSRange] = [:]
    /// Comments whose quote is gone, by their place (a resolved one too).
    private var lost: Set<Int64> = []
    package private(set) var errorMessage: String?
    /// The comment being typed. Kept here, so it outlives the text view, which goes away while the panel cannot take a
    /// comment; its passage is selected again. Cleared once stored, or by the owner.
    package var draft = "" {
        didSet { if draft != oldValue { draftRevision += 1 } }
    }
    /// Tells the submitted draft from the same words typed again.
    @ObservationIgnored private var draftRevision = 0
    /// A comment is being stored. Kept here for the same reason: a rebuilt text view must not store it again.
    package private(set) var isAdding = false
    /// The versions of the visible branch, ascending, as last loaded.
    private var versions: [ChatArtifact] = []
    /// The versions the panel last asked for; `versions` follows once the writes before that landed.
    private var requested: [ChatArtifact] = []
    /// The comments stand on the version the panel shows; false while a sync waits for an earlier write.
    package var isCurrent: Bool { artifact?.id == requested.last?.id && artifact?.content == requested.last?.content }
    /// Rendered versions by row id. A version can be rewritten in place, so each is kept with its content's hash.
    @ObservationIgnored private(set) var texts: [Int64: (hash: Int, rendered: RenderedDocument)] = [:]
    @ObservationIgnored private let db: any DatabaseReader
    @ObservationIgnored private let writer: any ChatArtifactWriting
    @ObservationIgnored private let writes = SerialWrites()
    /// One write per comment at a time (Delete, Resolve).
    @ObservationIgnored private var changing: Set<Int64> = []

    package init(db: any DatabaseReader, writer: any ChatArtifactWriting, conversationID: Int64, key: String) {
        self.db = db
        self.writer = writer
        self.conversationID = conversationID
        self.key = key
    }

    // MARK: - Groups

    /// Unsent comments still in the text, in text order, then by id: what "Send N comments" sends.
    package var unsent: [ArtifactComment] {
        comments.filter { $0.status == .open && !lost.contains($0.id) }.sorted { lhs, rhs in
            (ranges[lhs.id]?.location ?? .max, lhs.id) < (ranges[rhs.id]?.location ?? .max, rhs.id)
        }
    }

    package var sent: [ArtifactComment] { comments.filter { $0.status == .sent && !lost.contains($0.id) } }
    package var resolved: [ArtifactComment] { comments.filter { $0.status == .resolved } }
    package var outdated: [ArtifactComment] { comments.filter(isOutdated) }

    private func isOutdated(_ comment: ArtifactComment) -> Bool {
        comment.status != .resolved && lost.contains(comment.id)
    }

    package func content(of comment: ArtifactComment) -> CommentThreadContent {
        comment.content(outdated: isOutdated(comment))
    }

    /// Only an unsent comment can be deleted, outdated or not; not while a write of it is under way.
    package func offersDelete(_ comment: ArtifactComment) -> Bool {
        comment.status == .open && !isChanging(comment.id)
    }

    /// A sent comment is part of the conversation: it is resolved, outdated or not.
    package func offersResolve(_ comment: ArtifactComment) -> Bool {
        (comment.status == .sent || comment.status == .outdated) && !isChanging(comment.id)
    }

    package func threadID(at location: Int) -> Int64? {
        ranges.first { NSLocationInRange(location, $0.value) }?.key
    }

    // MARK: - Loading

    /// Finds every comment on `versions` (the visible branch's, ascending). Called on every panel reload: open, a
    /// finished turn, the owner's edit, another answer shown.
    package func sync(versions: [ChatArtifact]) {
        requested = versions
        guard writes.depth == 0 else {
            // An earlier write has not landed yet: read once it has.
            writes.start { [self] in load(versions) }
            return
        }
        load(versions)
    }

    private func load(_ versions: [ChatArtifact]) {
        self.versions = versions
        do {
            let loaded = try db.read { try ArtifactCommentQueries.comments($0, conversationID: conversationID, key: key) }
            let places = places(of: loaded)
            comments = loaded.filter { places[$0.id] != .hidden }
            ranges = places.compactMapValues { if case .live(let range) = $0 { range } else { nil } }
            lost = Set(places.filter { $0.value == .outdated }.keys)
            errorMessage = nil
        } catch {
            // The rows shown are the last ones read; their highlights belong to the text that was shown with them.
            rendered = versions.last.map(render)
            ranges = [:]
            errorMessage = "Could not load the comments: \(error.localizedDescription)"
        }
    }

    /// Renders the last version, and of the others only those the walk asks for; only these stay rendered.
    private func places(of comments: [ArtifactComment]) -> [Int64: ArtifactCommentPlace] {
        var used = Set(versions.suffix(1).map(\.id))
        rendered = versions.last.map(render)
        func text(_ version: ChatArtifact) -> String {
            used.insert(version.id)
            return render(version).text
        }
        let places = ArtifactCommentReanchor.places(comments, versions: versions.map { version in
            ArtifactVersionText(version: version.version, csv: version.kind == "table", text: text(version))
        })
        texts = texts.filter { used.contains($0.key) }
        return places
    }

    private func render(_ version: ChatArtifact) -> RenderedDocument {
        let hash = [version.kind, version.meta["language"] ?? "", version.content].hashValue
        if let kept = texts[version.id], kept.hash == hash { return kept.rendered }
        let rendered = ArtifactCommentText.render(kind: version.kind, content: version.content, language: version.meta["language"])
        texts[version.id] = (hash, rendered)
        return rendered
    }

    /// Re-reads the rows and finds them on the versions last asked for (after
    /// the chat marked some sent, or a test's direct write).
    package func reload() {
        sync(versions: requested)
    }

    // MARK: - Owner actions

    /// true once the comment is stored. `draft` keeps its text until then, and what was typed meanwhile, be it the same
    /// words. While an earlier add is under way (`isAdding`) it stores nothing and says nothing.
    @discardableResult
    package func add(body: String, selection: NSRange) async -> Bool {
        guard !isAdding else { return false }
        guard isCurrent else {
            errorMessage = "Could not save the comment: another version is shown now. Select the passage again."
            return false
        }
        guard let artifact, let rendered, selection.length > 0,
              let range = Range(selection, in: rendered.text),
              !body.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else {
            errorMessage = "Could not save the comment: select the passage again."
            return false
        }
        let anchor = CommentAnchor.make(text: rendered.text, range: range, headings: rendered.headingOffsets)
        let version = artifact.version
        let submitted = draft == body ? draftRevision : nil
        isAdding = true
        defer { isAdding = false }
        return await writes.run { [self] in
            do {
                _ = try await writer.addComment(conversationID: conversationID, key: key, version: version,
                                                anchor: anchor, body: body)
                if submitted == draftRevision { draft = "" }
                load(versions)
                return true
            } catch {
                errorMessage = "Could not save the comment: \(error.localizedDescription)"
                return false
            }
        }
    }

    /// The comment stays listed until its delete landed; a second press
    /// meanwhile does nothing.
    package func delete(_ id: Int64) {
        write(id) { [writer, conversationID] in try await writer.deleteComment(conversationID: conversationID, id: id) }
    }

    package func resolve(_ id: Int64) {
        write(id) { [writer, conversationID] in try await writer.resolveComment(conversationID: conversationID, id: id) }
    }

    /// A Delete or Resolve of `id` is under way.
    package func isChanging(_ id: Int64) -> Bool {
        changing.contains(id)
    }

    /// Returns once every write asked for so far has landed (tests).
    package func writesSettled() async {
        await writes.idle()
    }

    /// The owner message for "Send N comments" and the ids it carries; nil
    /// when nothing is unsent.
    package func outgoing() -> ArtifactCommentMessage.Outgoing? {
        guard let artifact else { return nil }
        let pending = unsent
        guard let text = ArtifactCommentMessage.compose(title: artifact.title, key: key,
                                                        version: artifact.version, comments: pending) else { return nil }
        return ArtifactCommentMessage.Outgoing(text: text, ids: pending.map(\.id))
    }

    private func write(_ id: Int64, _ change: @escaping @MainActor () async throws -> Void) {
        guard changing.insert(id).inserted else { return }
        writes.start { [self] in
            defer { changing.remove(id) }
            do {
                try await change()
                load(versions)
            } catch {
                errorMessage = "Could not update the comment: \(error.localizedDescription)"
            }
        }
    }
}
