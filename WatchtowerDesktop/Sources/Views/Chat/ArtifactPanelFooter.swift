import DesignKit
import SwiftUI
import WatchtowerChatText
import WatchtowerCore

/// The actions under an artifact. With less room the buttons give up their words, the least used ones first, and are told
/// apart by their icon, tooltip and spoken name; nothing is cut off.
struct ArtifactPanelFooter: View {
    /// How much of the buttons' words there is room for.
    enum Words: CaseIterable { case all, main, none }

    /// The narrowest panel (`ChatView`'s inspector column).
    static let narrowestPanel: CGFloat = 320

    @Bindable var model: ArtifactPanelModel
    let gmailConnected: Bool
    let slackLinks: SlackLinkResolver?
    let run: (ChatArtifactAction) -> Void
    /// The notice of an action that answers later, for the artifact it was raised on.
    let laterNotice: () -> (String) -> Void
    let reloadPage: () -> Void

    var body: some View {
        ViewThatFits(in: .horizontal) {
            row(.all)
            row(.main)
            row(.none)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(Spacing.cozy)
    }

    func row(_ words: Words) -> some View {
        HStack(spacing: words == .none ? Spacing.small : Spacing.regular) {
            if let draft = model.displayed {
                actions(draft, words)
                    .labelStyle(FooterLabelStyle(showsTitle: words != .none, showsIcon: words == .none))
            }
            if let state = model.knowledgeState {
                let blocked = model.displayed == nil ? nil : model.knowledgeKeepBlocked
                knowledgeControl(state, blocked: blocked != nil)
                    .labelStyle(FooterLabelStyle(showsTitle: words == .all))
                    .disabled(model.displayed?.isComplete == false || (state == .add && blocked != nil))
                    .help(words == .all ? blocked ?? knowledgeHelp(state) : "\(state.title). \(blocked ?? knowledgeHelp(state))")
            }
            if let draft = model.displayed, draft.kind == "html" {
                if words == .none {
                    Menu {
                        htmlActions(draft).labelStyle(.titleAndIcon)
                    } label: {
                        Label("Page", systemImage: "ellipsis")
                    }
                    .menuStyle(.button)
                    .labelStyle(.iconOnly)
                    .help("Reload, open in a window or present the page")
                } else {
                    htmlActions(draft).labelStyle(FooterLabelStyle(showsTitle: words == .all))
                }
            }
        }
        .lineLimit(1)
        .fixedSize()
    }

    @ViewBuilder
    private func actions(_ draft: ArtifactDraft, _ words: Words) -> some View {
        Button { model.beginEdit() } label: { Label("Edit", systemImage: "pencil") }
            .disabled(model.liveDraft != nil)
            .help("Edit")
        if model.canShowChanges {
            Toggle(isOn: $model.showsChanges) { Label("Show changes", systemImage: "plus.forwardslash.minus") }
                .toggleStyle(.button)
                .help(model.showsChanges ? "Show the text again" : "Show what changed since the version before")
                .accessibilityIdentifier("chat.artifactPanel.showChanges")
        }
        Button { run(.copy(draft.content)) } label: { Label("Copy", systemImage: "doc.on.doc") }
            .help("Copy")
        exportControl(draft)
        Group {
            if ArtifactPrint.offersPrint(draft) {
                // ⌘P while the panel shows a printable artifact; the
                // print panel's PDF menu saves it as a PDF.
                Button {
                    ArtifactPrinter.print(draft, window: NSApp.keyWindow ?? NSApp.mainWindow, onError: laterNotice())
                } label: { Label("Print…", systemImage: "printer") }
                    .keyboardShortcut("p", modifiers: .command)
                    .disabled(!ArtifactPrint.canPrint(draft))
                    .help("Print, or save as a PDF from the print panel")
            }
            ForEach(ArtifactActions.kindActions(for: draft, gmailConnected: gmailConnected, slackLinks: slackLinks), id: \.title) { item in
                Button { run(item.action) } label: { Label(item.title, systemImage: item.systemImage) }
                    .help(item.title)
            }
            .disabled(!draft.isComplete)
        }
        .labelStyle(FooterLabelStyle(showsTitle: words == .all))
    }

    /// One way out of the app; a document has two formats to choose from.
    @ViewBuilder
    private func exportControl(_ draft: ArtifactDraft) -> some View {
        if ArtifactPrint.offersWord(draft) {
            Menu {
                Button("Markdown…") { ArtifactExporter.export(draft, onError: laterNotice()) }
                Button("Word…") { ArtifactExporter.exportWord(draft, onError: laterNotice()) }
                    .disabled(!ArtifactPrint.canExportWord(draft))
            } label: {
                Label("Export", systemImage: "square.and.arrow.up")
            }
            .menuStyle(.button)
            .help("Export as Markdown or Word")
        } else {
            Button { ArtifactExporter.export(draft, onError: laterNotice()) } label: {
                Label("Export…", systemImage: "square.and.arrow.up")
            }
            .help("Export as a file")
        }
    }

    /// The knowledge control. `blocked` (LIVE-01): Add is disabled by the
    /// caller; Update offers only Remove, so an earlier pin can still go.
    @ViewBuilder
    private func knowledgeControl(_ state: ArtifactKnowledgeState, blocked: Bool) -> some View {
        if state == .update, blocked {
            let remove = ArtifactKnowledgeState.remove
            Button { Task { await model.removeKnowledge() } } label: {
                Label(remove.title, systemImage: remove.systemImage)
            }
        } else if state == .update {
            Menu {
                Button(ArtifactKnowledgeState.remove.title, systemImage: ArtifactKnowledgeState.remove.systemImage) {
                    Task { await model.removeKnowledge() }
                }
                .labelStyle(.titleAndIcon)
            } label: {
                Label(state.title, systemImage: state.systemImage)
            } primaryAction: {
                Task { await model.toggleKnowledge() }
            }
        } else {
            Button { Task { await model.toggleKnowledge() } } label: {
                Label(state.title, systemImage: state.systemImage)
            }
        }
    }

    private func knowledgeHelp(_ state: ArtifactKnowledgeState) -> String {
        switch state {
        case .add: return "Make this version searchable in Knowledge"
        case .update:
            guard let kept = model.keptElsewhere else { return "Replace the kept version with the one shown" }
            return "Replace v\(kept), kept from another answer, with the version shown"
        case .remove: return "Stop keeping this artifact in Knowledge"
        }
    }

    /// View-only: Reload and a big window (Present = full screen at once).
    /// The page never goes to a browser or any networked app (CHAT-05).
    private func htmlActions(_ draft: ArtifactDraft) -> some View {
        Group {
            Button(action: reloadPage) { Label("Reload", systemImage: "arrow.clockwise") }
                .help("Load the page again")
            Button {
                HTMLPreviewWindow.show(.page(draft.content), title: draft.title, fullScreen: false)
            } label: { Label("Open in Window", systemImage: "macwindow") }
                .help("Open in a window")
            Button {
                HTMLPreviewWindow.show(.page(draft.content), title: draft.title, fullScreen: true)
            } label: { Label("Present", systemImage: "play.rectangle") }
                .help("Full screen; the arrow keys page through a deck, Esc leaves")
        }
        .disabled(!draft.isComplete)
    }
}

/// A button's words, its icon, or both. The icon alone is still spoken by its words.
private struct FooterLabelStyle: LabelStyle {
    var showsTitle: Bool
    var showsIcon = true

    func makeBody(configuration: Configuration) -> some View {
        if showsTitle, showsIcon {
            HStack(spacing: Spacing.tight) {
                configuration.icon
                configuration.title
            }
        } else if showsTitle {
            configuration.title
        } else {
            Label(configuration).labelStyle(.iconOnly)
        }
    }
}
