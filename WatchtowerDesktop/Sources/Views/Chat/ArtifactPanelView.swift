import SwiftUI
import WatchtowerCore
import WatchtowerChatText
import ChatUI

struct ArtifactPanelView: View {
    @Bindable var model: ArtifactPanelModel
    let gmailConnected: Bool
    let slackLinks: SlackLinkResolver?
    /// No answer is streaming (the chat refuses a second turn anyway).
    let canSendComments: Bool
    var expand: ChatInspectorExpandButton?
    /// "All 4": back to the list of the chat's artifacts.
    var back = ArtifactListPresentation.backTitle(nil)
    var onBack: (() -> Void)?
    /// "Send N comments" — the chat sends them as the owner's message.
    let onSendComments: () -> Void
    var onClose: () -> Void

    @State private var notice: String?
    /// Drops a late notice raised on an artifact no longer shown.
    @State private var noticeGate = ArtifactNoticeGate()
    /// Bumped by Reload on an html artifact.
    @State private var htmlReload = 0
    /// The comment list is open. Survives new comments, versions and
    /// launches; a click on a highlight opens it on that thread.
    @AppStorage("chat.artifact.commentsVisible") private var showComments = true
    /// The raw source under the placeholder of a first version being written.
    @State private var showSource = false

    var body: some View {
        VStack(spacing: 0) {
            header
            Divider()
            statusBanner
            if let error = model.errorMessage ?? notice {
                Text(error)
                    .font(.caption)
                    .foregroundStyle(model.errorMessage != nil ? .red : .secondary)
                    .padding(8)
            }
            content
            Divider()
            toolbar
        }
        // A notice belongs to the artifact it was raised on.
        .onChange(of: shownArtifact) {
            notice = nil
            noticeGate.advance()
            showSource = false
        }
        // Esc while the focus is inside the panel (the composer keeps its own Esc): `escapeAction` decides.
        .onExitCommand {
            switch model.escapeAction {
            case .close: onClose()
            case .cancelEdit: model.cancelEdit()
            case .ignore: break
            }
        }
        .task(id: model.turnNote) {
            guard model.turnNote?.clearsItself == true else { return }
            try? await Task.sleep(for: .seconds(3))
            if !Task.isCancelled { model.clearUpdateNote() }
        }
    }

    /// Which artifact and version the panel shows.
    private var shownArtifact: ShownArtifact {
        ShownArtifact(model: ObjectIdentifier(model), version: model.selectedVersion)
    }

    private struct ShownArtifact: Equatable {
        let model: ObjectIdentifier
        let version: Int?
    }

    /// Sets the notice of an action that answers later (a panel, a print
    /// job) only while the same artifact is still shown. The gate, not a
    /// comparison of `shownArtifact`: the closure holds a copy of this view,
    /// whose `model` stays the artifact it was raised on after the chat
    /// shows another one in the same panel.
    private func noticeForShown() -> (String) -> Void {
        noticeGate.guarded { notice = $0 }
    }

    /// With no room for the title and the button's words, the button is its icon.
    private var header: some View {
        ViewThatFits(in: .horizontal) {
            headerRow(namesComments: true)
            headerRow(namesComments: false)
        }
    }

    private func headerRow(namesComments: Bool) -> some View {
        HStack(spacing: 8) {
            if let onBack {
                Button(action: onBack) { Label(back, systemImage: "chevron.left") }
                    .buttonStyle(.kitQuiet)
                    .controlSize(.small)
                    .fixedSize()
                    .help("All artifacts of this chat")
                    .accessibilityIdentifier("chat.artifactPanel.back")
            }
            Image(systemName: ArtifactViewer.icon(for: model.displayed?.kind ?? "document"))
            Text(model.displayed?.title ?? model.key)
                .font(.headline)
                .lineLimit(1)
            if let label = model.versionLabel {
                Text(label)
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .monospacedDigit()
                    .lineLimit(1)
                    .accessibilityIdentifier("chat.artifactPanel.version")
            }
            if model.selectedArtifact?.edited == true && model.liveDraft == nil {
                Text("edited").font(.caption).foregroundStyle(.secondary).lineLimit(1)
            }
            Spacer()
            if model.canComment && !isHTML {
                Toggle(isOn: $showComments) {
                    if namesComments {
                        Label(commentsLabel, systemImage: "sidebar.right")
                    } else {
                        Image(systemName: "sidebar.right")
                    }
                }
                .fixedSize()
                .toggleStyle(.button)
                .buttonStyle(.borderless)
                .disabled(model.comments.comments.isEmpty)
                .help(commentsHelp(named: namesComments))
                .accessibilityLabel(commentsLabel)
            }
            if model.versions.count > 1 {
                Picker("Version", selection: Binding(get: { model.selectedVersion }, set: { model.choose($0) })) {
                    Text("Latest").tag(Int?.none)
                    ForEach(model.versions) { version in
                        Text("v\(version.version)").tag(Optional(version.version))
                    }
                }
                .labelsHidden()
                .frame(width: 100)
            }
            if let expand { expand }
            Button(action: onClose) { Image(systemName: "xmark") }
                .buttonStyle(.borderless)
                .help("Close (Esc)")
                .accessibilityLabel("Close")
        }
        .padding(10)
    }

    /// Over a stored version: the next one is being written (spinner, size, why it stopped growing), then how the
    /// turn ended (briefly "Updated to vN"; a stopped or failed answer stays). With no stored version a failure
    /// takes the empty state's place instead.
    @ViewBuilder private var statusBanner: some View {
        if let saved = model.savedElsewhereText {
            Label(saved, systemImage: "info.circle")
                .modifier(PanelBannerStyle())
                .accessibilityIdentifier("chat.artifactPanel.savedElsewhere")
        }
        if let ready = model.readyVersion {
            HStack(spacing: Spacing.compact) {
                Text("v\(ready) is ready").monospacedDigit()
                Button("Show") { model.showReadyVersion() }
                    .buttonStyle(.kitQuiet)
                    .controlSize(.small)
            }
            .modifier(PanelBannerStyle())
            .accessibilityIdentifier("chat.artifactPanel.ready")
        }
        if let writing = model.writing, writing.previousVersion != nil {
            VStack(alignment: .leading, spacing: Spacing.tight) {
                HStack(spacing: Spacing.compact) {
                    ProgressView().controlSize(.mini)
                    Text(writing.bannerText).monospacedDigit()
                }
                if let cut = writing.cutNotice {
                    Text(cut).foregroundStyle(.secondary)
                }
            }
            .modifier(PanelBannerStyle())
            .accessibilityIdentifier("chat.artifactPanel.writing")
        } else if let hint = model.writingElsewhereHint {
            HStack(spacing: Spacing.compact) {
                ProgressView().controlSize(.mini)
                Text(hint)
            }
            .modifier(PanelBannerStyle())
            .accessibilityIdentifier("chat.artifactPanel.writingElsewhere")
        } else if let note = model.turnNote, !model.versions.isEmpty {
            Label(note.text, systemImage: note.systemImage)
                .modifier(PanelBannerStyle())
                .accessibilityIdentifier("chat.artifactPanel.turnNote")
        }
    }

    /// A first version being written: a placeholder with its size, the raw source behind "Show source".
    private func writingPlaceholder(_ writing: ArtifactWritingState, draft: ArtifactDraft) -> some View {
        VStack(spacing: 0) {
            if !showSource { Spacer(minLength: 0) }
            VStack(spacing: Spacing.regular) {
                ProgressView().controlSize(.small)
                Text(writing.placeholderTitle).font(.headline).multilineTextAlignment(.center)
                Text(writing.placeholderSize).font(.caption).foregroundStyle(.secondary).monospacedDigit()
                if let cut = writing.cutNotice {
                    Text(cut).font(.caption).foregroundStyle(.secondary).multilineTextAlignment(.center)
                }
                Button(showSource ? "Hide source" : "Show source") { showSource.toggle() }
                    .buttonStyle(.kitQuiet)
                    .accessibilityIdentifier("chat.artifactPanel.showSource")
            }
            .padding(Spacing.large)
            if showSource {
                ScrollView {
                    ArtifactContentView(draft: draft)
                        .padding(Spacing.medium)
                        .frame(maxWidth: .infinity, alignment: .leading)
                }
            } else {
                Spacer(minLength: 0)
            }
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .accessibilityIdentifier("chat.artifactPanel.placeholder")
    }

    /// The panel has only a first version being written: no stored version to act on yet.
    private var isPlaceholder: Bool { model.writing.map { $0.previousVersion == nil } ?? false }

    /// An html artifact renders as a page: no passage comments on it.
    private var isHTML: Bool { model.displayed?.kind == "html" }

    /// The threads the list shows outside its Outdated/Resolved groups.
    private var commentCount: Int {
        model.comments.unsent.count + model.comments.sent.count
    }

    private var commentsLabel: String {
        commentCount == 0 ? "Comments" : "Comments (\(commentCount))"
    }

    /// The icon alone says in its tooltip what the button's words would.
    private func commentsHelp(named: Bool) -> String {
        let action = showComments ? "Hide the comments" : "Show the comments"
        let help = model.comments.comments.isEmpty ? "Select a passage to comment on it" : action
        return named ? help : "\(commentsLabel). \(help)"
    }

    @ViewBuilder
    private var content: some View {
        if model.showsEditor {
            TextEditor(text: $model.editText)
                .font(.system(.body, design: .monospaced))
                .padding(6)
        } else if model.isShowingChanges {
            ArtifactDiffView(changes: model.changes)
        } else if let writing = model.writing, writing.previousVersion == nil, let draft = model.displayed {
            writingPlaceholder(writing, draft: draft)
        } else if let draft = model.displayed, draft.kind == "html", draft.isComplete {
            // Sandboxed: no network, no bridge; only the owner's click opens a web link, in the browser (#535, #1203).
            SandboxedHTMLView(content: .page(draft.content), reloadToken: htmlReload)
        } else if model.canComment, let rendered = model.comments.rendered, !rendered.text.isEmpty, let draft = model.displayed {
            // The latest version: one view to read and to comment on.
            ArtifactCommentsView(
                comments: model.comments, rendered: rendered, fields: ArtifactField.fields(of: draft),
                canSend: canSendComments, showsList: $showComments, onSend: onSendComments
            )
        } else if let draft = model.displayed {
            // An older version, or the latest stored one while the next is written.
            ScrollView {
                ArtifactContentView(draft: draft)
                    .padding(12)
                    .frame(maxWidth: .infinity, alignment: .leading)
            }
        } else {
            if let note = model.turnNote {
                ContentUnavailableView(note.text, systemImage: note.systemImage)
            } else {
                ContentUnavailableView("Nothing here yet", systemImage: "doc")
            }
        }
    }

    @ViewBuilder private var toolbar: some View {
        if model.isEditing {
            HStack(spacing: Spacing.regular) {
                ArtifactEditActions(model: model)
                Spacer()
            }
            .padding(Spacing.cozy)
        } else if !isPlaceholder {
            ArtifactPanelFooter(model: model, gmailConnected: gmailConnected, slackLinks: slackLinks, run: run,
                                laterNotice: noticeForShown) { htmlReload += 1 }
        }
    }

    private func run(_ action: ChatArtifactAction) {
        let outcome = ArtifactActionPerformer.perform(action)
        if case .copyThenOpen(_, let url) = action, outcome.copied {
            notice = url == nil ? "Copied to the clipboard." : "Copied to the clipboard — paste it into the opened draft."
        } else if case .copy = action, outcome.copied {
            notice = "Copied to the clipboard."
        } else {
            notice = nil
        }
    }
}

/// The slim line under the panel's header, and over the list of artifacts.
struct PanelBannerStyle: ViewModifier {
    func body(content: Content) -> some View {
        VStack(spacing: 0) {
            content
                .font(.caption)
                .padding(.horizontal, Spacing.cozy)
                .padding(.vertical, Spacing.compact)
                .frame(maxWidth: .infinity, alignment: .leading)
                .background(Fill.card)
            Divider()
        }
    }
}

private struct ArtifactContentView: View {
    let draft: ArtifactDraft

    var body: some View {
        switch draft.kind {
        case "table":
            CSVGridView(rows: CSVTable.parse(draft.content))
        case "code":
            MarkdownView(text: "````\(draft.meta["language"] ?? "")\n\(draft.content)\n````")
        case "html":
            // Still being written: its source (behind "Show source"); the page renders once complete.
            MarkdownView(text: "````html\n\(draft.content)\n````")
        case "email", "slack", "event":
            VStack(alignment: .leading, spacing: 8) {
                let header = ArtifactField.fields(of: draft)
                if !header.isEmpty {
                    ArtifactFieldsHeader(fields: header)
                    Divider()
                }
                Text(draft.content).textSelection(.enabled)
            }
        default:
            MarkdownView(text: draft.content)
        }
    }
}

private struct CSVGridView: View {
    let rows: [[String]]

    var body: some View {
        let width = rows.map(\.count).max() ?? 0
        ScrollView(.horizontal) {
            Grid(alignment: .leading, horizontalSpacing: 12, verticalSpacing: 6) {
                ForEach(Array(rows.enumerated()), id: \.offset) { index, row in
                    GridRow {
                        ForEach(0..<width, id: \.self) { column in
                            Text(column < row.count ? row[column] : "")
                                .fontWeight(index == 0 ? .semibold : .regular)
                                .textSelection(.enabled)
                        }
                    }
                    if index == 0 { Divider() }
                }
            }
        }
    }
}
