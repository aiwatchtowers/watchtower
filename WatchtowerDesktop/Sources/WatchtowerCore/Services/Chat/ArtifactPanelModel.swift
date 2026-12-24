import Foundation
import GRDB
import Observation
import WatchtowerChatText

/// State of the artifact side panel for one (conversation, key). Owned by
/// ChatViewModel so the panel survives navigation like the turn itself.
@MainActor @Observable
package final class ArtifactPanelModel {
    package let conversationID: Int64
    package let key: String
    /// The versions on the visible branch, ascending; the last is the current one.
    package private(set) var versions: [ChatArtifact] = [] {
        didSet { updateChanges() }
    }
    /// The key's highest version on any branch: the next one written is the number after it.
    private var highestVersion: Int?
    /// nil = follow the latest version (and a live draft while a turn writes this key).
    package var selectedVersion: Int? {
        didSet {
            newVersion = nil
            updateChanges()
        }
    }
    /// The version that came while the owner looked at this branch, after they chose one: the only news. One that another
    /// branch had, or that came with the branch, is not.
    private var newVersion: Int?
    /// The message the chat stood on at the last read, the end of the branch shown.
    @ObservationIgnored private var leafID: Int64?
    package private(set) var liveDraft: ArtifactDraft? {
        didSet { updateChanges() }
    }
    /// The reply's live text stopped at the feed's cap (`textCut`) while this key's draft was being written: the
    /// draft stops growing until the answer ends.
    package private(set) var liveTextCut = false
    /// What the panel says about the turn that last wrote this key once it ended ("Updated to v4", stopped, failed);
    /// a self-clearing note goes with `clearUpdateNote()`, every note with the next streamed draft or once another version is the current one (`reload()`).
    package private(set) var turnNote: ArtifactTurnNote?
    /// The version a finished turn stored over the one the panel showed while writing.
    package var justUpdatedTo: Int? {
        if case .updated(let version) = turnNote { return version }
        return nil
    }
    /// The key's highest version on any branch while this turn wrote the next one: recorded when the turn's first
    /// draft arrives over a stored version (finished or not), kept for the turn, cleared when it ends.
    package private(set) var writingOverVersion: Int?
    /// The current version when `writingOverVersion` was recorded; `nil` when the visible branch had none.
    @ObservationIgnored private var shownWhileWriting: Int?
    /// The reply whose draft `liveDraft` is: a draft belongs to one turn's message.
    package private(set) var liveMessageID: Int64?
    package private(set) var isEditing = false {
        didSet { updateChanges() }
    }
    package var editText = ""
    /// The version the open edit began from: another answer shown meanwhile does not become its base.
    private var editBase: ArtifactEditBase?
    /// The artifact changed under the open edit (another version, or the base's own text). Save then says so and stays
    /// the owner's choice: their text is written over the edit's base and becomes the next version, both are kept.
    package private(set) var editConflict: ArtifactEditConflict?
    /// The text of the version the warning names, as last read and as the owner knows it: the warning reads the same when
    /// that version is changed once more.
    @ObservationIgnored private var conflictContent: String?
    @ObservationIgnored private var knownConflictContent: String?
    /// The owner looks at the new version while their unsaved text waits in `editText`.
    package private(set) var isViewingOverDraft = false
    /// An edit is being written (board #670): Save waits for it.
    package private(set) var isSavingEdit = false
    /// The owner's last save, when it is on an answer that is not shown: said until that version is on screen.
    package private(set) var savedElsewhere: Int?
    /// The version the owner's last save stored, until a read finds it among the visible ones.
    @ObservationIgnored private var savedVersion: Int?
    /// The owner's last save that ended in an error, until a read tells whether it was stored after all.
    private var unconfirmedSave: UnconfirmedSave?
    /// The open edit is not saved, though the owner pressed Save: until a save lands, is found stored, or Cancel.
    package var hasFailedSave: Bool { isEditing && unconfirmedSave != nil }
    /// "Show changes" is on. It stays on over another version, which is then compared anew.
    package var showsChanges = false {
        didSet { updateChanges() }
    }
    /// The version on screen against the one before it; nil while that is being computed.
    package private(set) var changes: ArtifactChanges?
    /// What `changes` is, or will be, of.
    @ObservationIgnored private var comparedPair: ArtifactChanges.Pair?
    @ObservationIgnored package private(set) var changesTask: Task<Void, Never>?
    package private(set) var errorMessage: String?
    /// The last read failed: the rows here are those of the read before it.
    private var readFailed = false
    /// Why the open edit's last save failed: said after every read until the next Save or the edit's end, also when the
    /// panel left the screen and came back.
    @ObservationIgnored private var saveError: String?
    /// The turn that last ended here, until another draft is streamed or the panel leaves the screen.
    @ObservationIgnored private var endedTurn: EndedTurn?
    package var endedMessageID: Int64? { endedTurn?.messageID }

    private struct EndedTurn {
        let messageID: Int64?
        var outcome: ArtifactTurnOutcome
        let title: String
        let before: Int?
        let shown: Int?
    }

    /// The artifact's title as last stored; on an answer without the artifact, as last seen.
    package private(set) var title: String
    /// The comments on this key, found on the versions of the visible branch.
    package let comments: ArtifactCommentsModel
    /// The version of this key pinned as knowledge, `nil` when it is not kept.
    package private(set) var keptVersion: Int?
    /// Why Add to Knowledge is unavailable: the conversation used Live Slack (LIVE-01).
    package private(set) var keepDisabledReason: String?
    /// Called after a keep / unkeep landed, so the card badges follow.
    @ObservationIgnored package var onKnowledgeChanged: (() -> Void)?
    /// Called after the owner's edit was stored, or found stored, also when the panel left the screen meanwhile: the
    /// chat's list changed.
    @ObservationIgnored package var onSaved: (() -> Void)?
    /// Called when a save is over, however it ended.
    @ObservationIgnored package var onSaveEnded: (() -> Void)?
    /// Reads the panel's rows; every write goes through `writer` (the engine, D19).
    @ObservationIgnored private let db: any DatabaseReader
    @ObservationIgnored private let writer: any ChatArtifactWriting

    package init(db: any DatabaseReader, writer: any ChatArtifactWriting, conversationID: Int64, key: String) {
        self.db = db
        self.writer = writer
        self.conversationID = conversationID
        self.key = key
        title = key
        comments = ArtifactCommentsModel(db: db, writer: writer, conversationID: conversationID, key: key)
        reload()
    }

    deinit { changesTask?.cancel() }

    package func reload() {
        do {
            let (known, leaf) = (highestVersion ?? 0, leafID)
            let isSameBranch: Bool
            (versions, highestVersion, leafID, isSameBranch) = try db.read {
                (try ChatArtifactQueries.versions($0, conversationID: conversationID, key: key),
                 try ChatArtifactQueries.highestVersion($0, conversationID: conversationID, key: key),
                 try ChatArtifactQueries.activeLeaf($0, conversationID: conversationID),
                 try leaf.map { [db = $0] in
                     try ChatArtifactQueries.isOnBranch(db, conversationID: conversationID, leaf: $0)
                 } ?? true)
            }
            if !isSameBranch {
                // What was told is about the answer that was left.
                (newVersion, turnNote, endedTurn) = (nil, nil, nil)
            } else if let latest = versions.last?.version, latest > known {
                newVersion = latest
            }
            if let last = versions.last { title = last.title.isEmpty ? key : last.title }
            adoptUnconfirmedSave()
            if let selected = selectedVersion, !versions.contains(where: { $0.version == selected }) {
                selectedVersion = nil
            }
            keptVersion = try db.read {
                try ChatArtifactQueries.keptVersion($0, conversationID: conversationID, artifactKey: key)
            }
            let live = try db.read { try LiveSlackMark.isMarked($0, conversationID: conversationID) }
            keepDisabledReason = live ? Self.liveSlackReason : nil
            comments.sync(versions: versions)
            if let saved = savedVersion, versions.contains(where: { $0.version == saved }) { savedVersion = nil }
            savedElsewhere = savedVersion
            updateEditConflict()
            // Another version than the note speaks of (an edit saved, another turn or answer) makes it stale.
            if let note = turnNote, (versions.last?.version ?? 0) != note.latestVersion { turnNote = nil }
            errorMessage = saveError
            readFailed = false
        } catch {
            readFailed = true
            errorMessage = "Could not load the artifact: \(error.localizedDescription)"
        }
    }

    /// Compares the visible versions with what the edit began from. A version of another branch is neither: the base
    /// that is not listed has not changed, and an older number did not come later. Not while a save runs: the version
    /// it stores is the owner's own, and the save reads again when it ends.
    private func updateEditConflict() {
        guard !isSavingEdit else { return }
        guard var base = editBase else {
            setConflict(nil)
            return
        }
        if base.id == nil, let saved = versions.first(where: { $0.version == base.version }) {
            base.id = saved.id
            base.storedContent = saved.content
            editBase = base
        }
        if let last = versions.last, last.version > base.highestVersion {
            setConflict(.newVersion(last.version), content: last.content)
        } else if let row = versions.first(where: { $0.id == base.id }), row.content != base.storedContent {
            setConflict(.changedInPlace(row.version), content: row.content)
        } else {
            setConflict(nil)
        }
    }

    /// Another warning is one the owner sees; the same one over another text is not.
    private func setConflict(_ conflict: ArtifactEditConflict?, content: String? = nil) {
        conflictContent = content
        guard conflict != editConflict else { return }
        editConflict = conflict
        knownConflictContent = content
    }

    /// A save whose reply was lost (the host closed) may be stored: the owner's text as the latest version, or as a
    /// version later than the ones known when it was sent, is that save. Nothing is left to write then; with more typed
    /// since, the edit goes on over it.
    private func adoptUnconfirmedSave() {
        guard let save = unconfirmedSave, !isSavingEdit else { return }
        let latest = versions.last.flatMap { $0.content == save.content ? $0 : nil }
        guard let stored = latest ?? versions.last(where: { $0.version > save.after && $0.content == save.content }) else {
            return
        }
        unconfirmedSave = nil
        saveError = nil
        selectedVersion = nil
        if editText == save.content {
            cancelEdit()
        } else {
            editBase = ArtifactEditBase(id: stored.id, version: stored.version, content: stored.content,
                                        storedContent: stored.content, highestVersion: max(stored.version, save.after))
        }
        onSaved?()
    }

    package var selectedArtifact: ChatArtifact? {
        guard let selectedVersion else { return versions.last }
        return versions.first { $0.version == selectedVersion }
    }

    // MARK: - What changed

    /// The stored version on screen and the one before it on the visible branch, where they can be compared.
    private var comparablePair: ArtifactChanges.Pair? {
        // A whole draft is shown before it is stored.
        guard followedDraft?.isComplete != true, let shown = selectedArtifact,
              let index = versions.firstIndex(where: { $0.id == shown.id }),
              ArtifactDiff.isAvailable(kind: shown.kind, hasPrevious: index > 0, isEditing: isEditing) else { return nil }
        return .init(old: versions[index - 1], new: shown)
    }

    package var canShowChanges: Bool { comparablePair != nil }

    /// The change view stands in place of the text.
    package var isShowingChanges: Bool { showsChanges && canShowChanges }

    /// Compares what is on screen now, off the main actor; a comparison of anything else is cancelled and never shown.
    private func updateChanges() {
        let pair = showsChanges ? comparablePair : nil
        guard pair != comparedPair else { return }
        changesTask?.cancel()
        (comparedPair, changes, changesTask) = (pair, nil, nil)
        guard let pair else { return }
        changesTask = Task.detached(priority: .userInitiated) { [weak self] in
            let changes = ArtifactChanges(pair)
            await MainActor.run {
                if !Task.isCancelled { self?.changes = changes }
            }
        }
    }

    // MARK: - Following the newest

    /// The current version, when it came while the owner looked at an older one ("v5 is ready"). While an edit is open its
    /// own line (`editConflict`) says so.
    package var readyVersion: Int? {
        guard !isEditing, selectedVersion != nil, let newVersion, newVersion == versions.last?.version else { return nil }
        return newVersion
    }

    /// **Show** on that line: the newest, followed from now on.
    package func showReadyVersion() {
        guard readyVersion != nil else { return }
        selectedVersion = nil
    }

    /// The version menu; nil and the newest version follow the newest. A version chosen while the next one is being
    /// written stays chosen, also the newest of now: the owner asked for that text, not for the draft over it.
    package func choose(_ version: Int?) {
        selectedVersion = version == versions.last?.version && liveDraft == nil ? nil : version
    }

    /// The version menu is there: there is more than one text to choose from, the one being written included.
    package var offersVersions: Bool { versions.count > 1 || (versions.count == 1 && liveDraft != nil) }

    /// The branch on screen has no version of this artifact (another one has), and the panel has nothing else of it to
    /// say: it gives way to the list. Not after a failed read, which tells nothing of the branch, and not while a save
    /// runs: how it ends is said here.
    package var hasLeftTheBranch: Bool { hasNothingToShow && highestVersion != nil }

    /// No answer stored this artifact, and no turn that wrote it ended here.
    package var isStoredNowhere: Bool { hasNothingToShow && highestVersion == nil && endedTurn == nil }

    private var hasNothingToShow: Bool {
        versions.isEmpty && !readFailed && !isSavingEdit && liveDraft == nil && turnNote == nil && savedElsewhere == nil
    }

    /// The draft the panel follows: none while a version is chosen, or while it stands in for the editor with the
    /// owner's text behind it (that is a stored version, "See v5").
    private var followedDraft: ArtifactDraft? {
        selectedVersion == nil && !isViewingOverDraft ? liveDraft : nil
    }

    /// What the panel shows: the chosen version; following the latest, a live draft once it is whole, and while it
    /// is still being written the latest stored version (the panel renders it under a banner) or, for a first
    /// version, the draft (the panel shows a placeholder, its source on request).
    package var displayed: ArtifactDraft? {
        if let liveDraft = followedDraft {
            if !liveDraft.isComplete, let latest = versions.last { return latest.asDraft }
            return liveDraft
        }
        return selectedArtifact?.asDraft
    }

    /// The draft being written while the panel follows the latest version; `nil` otherwise.
    package var writing: ArtifactWritingState? {
        guard let liveDraft = followedDraft, !liveDraft.isComplete else { return nil }
        return ArtifactWritingState(
            title: liveDraft.title.isEmpty ? key : liveDraft.title,
            previousVersion: versions.last?.version,
            nextVersion: nextVersion,
            progress: ArtifactWritingProgress(content: liveDraft.content, isCut: liveTextCut)
        )
    }

    /// While the owner looks at a chosen version, or at one over their waiting text, the turn writing the next one: "v4 is being written".
    package var writingElsewhereHint: String? {
        guard followedDraft == nil, let liveDraft, !liveDraft.isComplete else { return nil }
        return "v\(nextVersion) is being written"
    }

    private var nextVersion: Int { (highestVersion ?? 0) + 1 }

    /// The header's version label: "v3", "v4 · writing" while the turn writes the next one, "v4" once its draft is
    /// whole (shown, not yet stored).
    package var versionLabel: String? {
        if let liveDraft = followedDraft {
            return liveDraft.isComplete ? "v\(nextVersion)" : "v\(nextVersion) · writing"
        }
        return selectedArtifact.map { "v\($0.version)" }
    }

    /// Comments go on the latest stored version, shown as stored: not an
    /// older version, not a version being written, not while editing or over
    /// the changes, not while the comments still stand on the version shown before.
    package var canComment: Bool {
        guard let latest = versions.last, liveDraft == nil, !showsEditor, !isShowingChanges, comments.isCurrent else { return false }
        return selectedArtifact?.id == latest.id
    }

    /// Feed with the streaming message's drafts (`parse(…, final: false).artifacts`); `liveTextCut` is the message's
    /// `textCut` (it concerns only the draft still open at the cut).
    package func applyStreaming(_ drafts: [ArtifactDraft], liveTextCut: Bool = false, messageID: Int64? = nil) {
        guard let draft = drafts.last(where: { $0.key == key }) else { return }
        liveDraft = draft
        liveMessageID = messageID
        self.liveTextCut = liveTextCut && !draft.isComplete
        turnNote = nil
        endedTurn = nil
        // Once per turn, from its first draft seen here, finished or not (a panel opened after the block closed).
        if writingOverVersion == nil, let highestVersion {
            writingOverVersion = highestVersion
            shownWhileWriting = versions.last?.version
        }
    }

    /// The turn ended and its artifacts are persisted: drop the draft, show the stored version. While the panel
    /// follows the latest, `turnNote` says how it ended: the new version over the one shown while writing, a stopped
    /// answer's stored version, or a failure that stored nothing. A panel pinned to a chosen version keeps it and
    /// says nothing.
    package func turnFinished(_ outcome: ArtifactTurnOutcome = .complete) {
        endedTurn = liveDraft.map {
            EndedTurn(messageID: liveMessageID, outcome: outcome, title: $0.title.isEmpty ? key : $0.title,
                      before: writingOverVersion, shown: shownWhileWriting)
        }
        dropLiveDraft()
        noteEnd()
    }

    /// The final status of the turn that ended here came after its end was told: told anew. False with nothing to correct.
    package func correctEnd(_ outcome: ArtifactTurnOutcome) -> Bool {
        guard let ended = endedTurn, ended.outcome != outcome else { return false }
        endedTurn?.outcome = outcome
        turnNote = nil
        noteEnd()
        return true
    }

    /// The answer is on the visible branch, as last read. An answer that is not known, or a read that failed, says nothing
    /// against it.
    private func isOnScreen(_ messageID: Int64?) -> Bool {
        guard let messageID, leafID != nil else { return true }
        return (try? db.read { try ChatArtifactQueries.isOnBranch($0, conversationID: conversationID, leaf: messageID) }) ?? true
    }

    private func noteEnd() {
        // This read may be the first on another branch: the one the turn wrote on, or one the owner chose meanwhile.
        let told = endedTurn
        reload()
        endedTurn = told.flatMap { isOnScreen($0.messageID) ? $0 : nil }
        guard selectedVersion == nil, let ended = endedTurn else { return }
        let (before, shown) = (ended.before, ended.shown)
        let after = versions.last?.version
        switch ended.outcome {
        case .complete:
            if let before, shown != nil, let after, after > before { turnNote = .updated(version: after) }
        case .stopped:
            if let after, after > (before ?? 0) { turnNote = .stopped(version: after) }
        case .failed:
            if let before, let shown {
                turnNote = .failedOver(kept: shown, next: before + 1)
            } else if versions.isEmpty {
                turnNote = .failedFirst(title: ended.title)
            }
        }
    }

    private func dropLiveDraft() {
        liveDraft = nil
        liveTextCut = false
        writingOverVersion = nil
        shownWhileWriting = nil
        liveMessageID = nil
    }

    /// The panel goes off screen with an edit open (`KeptArtifactEdits`): it comes back as that edit, without the draft
    /// or the note of a turn it no longer follows.
    func leaveScreen() {
        dropLiveDraft()
        turnNote = nil
        endedTurn = nil
        isViewingOverDraft = false
        showsChanges = false
    }

    /// Drops a note that goes by itself ("Updated to v4"); a stopped or failed note stays.
    package func clearUpdateNote() {
        if turnNote?.clearsItself == true { turnNote = nil }
    }

    /// The draft on screen belongs to a turn that is over: no reply is pending now, another reply is (a new turn
    /// started before this panel saw the old one end), or the pending reply no longer writes this key. The caller
    /// ends the old turn (`turnFinished`) before streaming the new one.
    package func draftOutlivedItsTurn(pendingMessageID: Int64?, drafts: [ArtifactDraft]) -> Bool {
        guard liveDraft != nil else { return false }
        guard let pendingMessageID, pendingMessageID == liveMessageID else { return true }
        return !drafts.contains { $0.key == key }
    }

    /// Where a save went that is not on screen.
    package var savedElsewhereText: String? {
        savedElsewhere.map { "Your edit was saved as v\($0) in another answer" }
    }

    /// What Esc does in the panel.
    package enum EscapeAction: Equatable { case close, cancelEdit, ignore }

    /// Esc closes the panel; with the editor open it cancels an unchanged edit and leaves a changed one alone (no
    /// typing lost to a stray key); while an edit is being saved, or waits behind the version shown, it does nothing.
    package var escapeAction: EscapeAction {
        if isSavingEdit { return .ignore }
        guard isEditing else { return .close }
        return !isViewingOverDraft && editText == editBase?.content ? .cancelEdit : .ignore
    }

    /// The panel shows the editor, not a version.
    package var showsEditor: Bool { isEditing && !isViewingOverDraft }

    /// Open on a card of `version`: the latest is followed, also for a version this answer does not have; another one is
    /// chosen. Nothing changes under an open edit.
    package func show(version: Int) {
        guard !isEditing else { return }
        reload()
        selectedVersion = version != versions.last?.version && versions.contains { $0.version == version } ? version : nil
    }

    package func beginEdit() {
        guard !isEditing, liveDraft == nil, let base = selectedArtifact else { return }
        editBase = ArtifactEditBase(id: base.id, version: base.version, content: base.content, storedContent: base.content,
                                    highestVersion: max(highestVersion ?? 0, base.version))
        editText = base.content
        isEditing = true
    }

    /// Drops the owner's text (the only thing that does, short of a save). With a change under the edit the panel then
    /// shows the latest version, not the edit's old base.
    package func cancelEdit() {
        if editConflict != nil || isViewingOverDraft { selectedVersion = nil }
        isEditing = false
        isViewingOverDraft = false
        editText = ""
        editBase = nil
        setConflict(nil)
        unconfirmedSave = nil
        // The save's own line goes with the edit; a failed read's stays.
        if errorMessage == saveError { errorMessage = nil }
        saveError = nil
    }

    /// "See v5": the new version in place of the editor; the owner's text waits (`backToEdit`).
    package func viewNewVersion() {
        guard isEditing, let editConflict else { return }
        selectedVersion = editConflict.version == versions.last?.version ? nil : editConflict.version
        isViewingOverDraft = true
        knownConflictContent = conflictContent
    }

    package func backToEdit() {
        isViewingOverDraft = false
        knownConflictContent = conflictContent
    }

    /// Stores the edit as a new version (the engine writes it, on the branch
    /// the owner sees, also when that changed while they typed).
    /// The editor stays open and editable meanwhile; it closes once the
    /// version landed, unless the owner typed on since — then it stays open
    /// over the new version with that text, also when that version is on an
    /// answer no longer shown (`savedElsewhere`). A save that ended in an
    /// error may be stored (`adoptUnconfirmedSave`): it is read for before
    /// anything is written again, and a change the owner does not know of yet
    /// stops the save: with its warning, or with a line when the version the
    /// warning names was changed once more.
    package func saveEdit() async {
        guard isEditing, !isSavingEdit else { return }
        saveError = nil
        if unconfirmedSave != nil {
            let known = editConflict
            reload()
            guard errorMessage == nil, isEditing, editConflict == nil || editConflict == known else { return }
            if let editConflict, conflictContent != knownConflictContent {
                knownConflictContent = conflictContent
                saveError = "v\(editConflict.version) was changed again. Save once more to keep your text."
                errorMessage = saveError
                return
            }
        }
        guard let base = editBase else { return }
        let text = editText
        // Over a change "Save mine" writes also an untouched text: the owner chose it over the new one.
        guard text != base.content || editConflict != nil else {
            cancelEdit()
            return
        }
        let after = max(highestVersion ?? 0, base.highestVersion)
        unconfirmedSave = nil
        knownConflictContent = conflictContent
        isSavingEdit = true
        defer { onSaveEnded?() }
        do {
            let stored = try await writer.edit(conversationID: conversationID, key: key, version: base.version, content: text)
            selectedVersion = nil
            savedVersion = stored
            if editText == text {
                cancelEdit()
            } else {
                editBase = ArtifactEditBase(id: nil, version: stored, content: text, storedContent: nil,
                                            highestVersion: max(stored, base.highestVersion))
            }
            isSavingEdit = false
            reload()
            onSaved?()
        } catch {
            isSavingEdit = false
            unconfirmedSave = UnconfirmedSave(content: text, after: after)
            reload()
            guard unconfirmedSave != nil else { return }
            errorMessage = "Could not save the edit: \(error.localizedDescription)"
            guard isEditing else { return }
            saveError = errorMessage
        }
    }

    /// The control for the shown version; `nil` for a draft still streaming,
    /// an edit in progress or a kind that is not knowledge. With no version
    /// on this answer, a pin made on another one can still be removed.
    package var knowledgeState: ArtifactKnowledgeState? {
        guard liveDraft == nil || selectedVersion != nil, !isEditing else { return nil }
        guard let shown = selectedArtifact else { return keptElsewhere == nil ? nil : .remove }
        return ArtifactKnowledgeState.for(kind: shown.kind, shownVersion: shown.version, keptVersion: keptVersion,
                                          keptIsVisible: keptElsewhere == nil)
    }

    /// The pinned version when it is not on the visible branch.
    package var keptElsewhere: Int? {
        guard let keptVersion, !versions.contains(where: { $0.version == keptVersion }) else { return nil }
        return keptVersion
    }

    package static let liveSlackReason = "Built on Live Slack answers, which are not kept"

    /// Why the shown control cannot keep this version (LIVE-01); `nil` when it
    /// can. Remove is never blocked: an earlier pin can always be dropped.
    package var knowledgeKeepBlocked: String? {
        knowledgeState == .remove ? nil : keepDisabledReason
    }

    /// Runs the press of the knowledge control: Add / Update pin the shown
    /// version, Remove drops the pin. A failure is shown, nothing changes.
    package func toggleKnowledge() async {
        guard let state = knowledgeState else { return }
        if state != .remove, keepDisabledReason != nil { return }
        await writeKnowledge(remove: state == .remove)
    }

    /// Drops the pin from the Update menu (kept version older than the shown one).
    package func removeKnowledge() async {
        guard knowledgeState != nil, keptVersion != nil else { return }
        await writeKnowledge(remove: true)
    }

    private func writeKnowledge(remove: Bool) async {
        do {
            if remove {
                try await writer.unkeep(conversationID: conversationID, key: key)
            } else {
                guard let shown = selectedArtifact else { return }
                try await writer.keep(conversationID: conversationID, key: key, version: shown.version)
            }
            reload()
            onKnowledgeChanged?()
        } catch let refused as ChatArtifactWriteRefused where refused.isLiveSlack && !remove {
            keepDisabledReason = Self.liveSlackReason
        } catch {
            errorMessage = "Could not update Knowledge: \(error.localizedDescription)"
        }
    }

    /// The key a streaming turn should auto-open: the block being written now,
    /// unless it is already shown or the owner closed it during this turn.
    package static func keyToAutoOpen(drafts: [ArtifactDraft], currentKey: String?, dismissedKeys: Set<String>) -> String? {
        guard let writing = drafts.last(where: { !$0.isComplete }),
              writing.key != currentKey,
              !dismissedKeys.contains(writing.key) else { return nil }
        return writing.key
    }
}
