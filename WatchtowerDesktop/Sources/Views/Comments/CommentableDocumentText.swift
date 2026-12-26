import SwiftUI
import WatchtowerCore
import ChatUI
import WatchtowerChatText

/// `DocumentTextView` with Google-Docs-style commenting: selecting text shows
/// a floating Comment button next to it (also "Comment…" in the context
/// menu), which opens a composer right at the selection. Used by the chat
/// artifact panel and an owner ask's review body.
///
/// The composer remembers the selection and `contentID` it opened on: if the
/// text is re-rendered while it is open, saving is refused with the typed
/// text kept (`SelectionCommentCheck`), since the remembered offsets point
/// into text that is gone.
struct CommentableDocumentText: View {
    let text: NSAttributedString
    let contentID: String
    @Binding var selection: NSRange
    /// The composer's typed text. Held by the host so it outlives this view
    /// (a document that briefly fails to read replaces it).
    @Binding var composerText: String
    var horizontalInset: CGFloat = ReadableColumn.minInset
    var scrollTarget: DocumentScrollTarget?
    /// `DocumentTextView`'s tracked ranges and highlights, passed through.
    var trackedRanges: [NSRange] = []
    var trackedRects: Binding<[NSRange: CGRect]> = .constant([:])
    var textExtent: Binding<CGRect?> = .constant(nil)
    var highlightRanges: [NSRange] = []
    /// `DocumentTextView.fitsContent` / `fittedHeight`, passed through.
    var fitsContent = false
    var fittedHeight: Binding<CGFloat?>?
    /// Saves a comment on `range`; returns whether it was saved. The saved
    /// text is then cleared (by the host when it passes `isHostSaving`) and
    /// the composer closes, unless more was typed or it was opened on another
    /// passage meanwhile. On false it stays open with the text and a generic
    /// note (none while `isHostSaving`); the host's own error line says why.
    /// nil offers no commenting: the text is only selectable.
    let onComment: ((_ body: String, _ range: NSRange) async -> Bool)?
    /// The host's own "a comment is being saved", read live, for a host whose
    /// save can outlive this view. Such a host clears `composerText` itself.
    /// nil: the view keeps both.
    var isHostSaving: (() -> Bool)?
    var onOpenLink: ((URL) -> Void)?
    let onClick: (Int) -> Void

    @State private var selectionRect: CGRect?
    @State private var composing = false
    @State private var saving = false
    @State private var composeRange = NSRange(location: 0, length: 0)
    @State private var composeContentID = ""
    @State private var composeError: String?
    /// Counts the composer's openings.
    @State private var composeID = 0
    @State private var buttonOrigin: CGPoint?
    @State private var containerSize = CGSize.zero

    private static let buttonSize = CGSize(width: 96, height: 24)

    var body: some View {
        GeometryReader { geo in
            DocumentTextView(
                text: text,
                contentID: contentID,
                selection: $selection,
                horizontalInset: horizontalInset,
                selectionRect: $selectionRect,
                onCommentRequest: onComment == nil ? nil : openComposer,
                scrollTarget: scrollTarget,
                trackedRanges: trackedRanges,
                trackedRects: trackedRects,
                textExtent: textExtent,
                highlightRanges: highlightRanges,
                onOpenLink: onOpenLink,
                fitsContent: fitsContent,
                fittedHeight: fittedHeight,
                onClick: onClick
            )
            .overlay(alignment: .topLeading) { commentButton(in: geo.size) }
            .onAppear { containerSize = geo.size }
            .onChange(of: geo.size) { _, size in containerSize = size }
        }
    }

    @ViewBuilder
    private func commentButton(in size: CGSize) -> some View {
        let live = selection.length > 0 && onComment != nil
            ? SelectionCommentPlacement.origin(selection: selectionRect, container: size, button: Self.buttonSize)
            : nil
        // While composing the button stays where it opened (top-left when the
        // selection was off screen): it anchors the popover.
        if let origin = composing ? buttonOrigin ?? live ?? .zero : live {
            Button(action: openComposer) {
                Label("Comment", systemImage: "text.bubble")
                    .font(.callout)
                    .lineLimit(1)
                    .frame(width: Self.buttonSize.width, height: Self.buttonSize.height)
            }
            .buttonStyle(FloatingCommentButtonStyle())
            .help("Comment on the selection")
            .popover(isPresented: $composing, arrowEdge: .trailing) { composer.popoverSurface() }
            // Padding, not offset: the popover anchors on the layout frame.
            .padding(.leading, origin.x)
            .padding(.top, origin.y)
        }
    }

    private func openComposer() {
        guard selection.length > 0, onComment != nil else { return }
        composeRange = selection
        composeContentID = contentID
        composeError = nil
        composeID += 1
        buttonOrigin = SelectionCommentPlacement.origin(
            selection: selectionRect, container: containerSize, button: Self.buttonSize
        )
        composing = true
    }

    private var composer: some View {
        VStack(alignment: .leading, spacing: 8) {
            Text("Comment on the selection").font(.headline)
            CommentTextEditor(text: $composerText, placeholder: "Write a comment", focusOnAppear: true,
                              minHeight: 90, maxHeight: 220, onSubmit: save)
                .frame(width: 320)
            if let composeError {
                Text(composeError).font(.caption).foregroundStyle(.red)
            } else if onComment == nil {
                // Commenting closed while composing (an ask's answer is
                // being sent): the typed text stays, Comment is disabled.
                Text(Self.closedNote).font(.caption).foregroundStyle(.secondary)
            }
            HStack {
                Text("⌘↩ or ⌃↩ to comment").font(.caption).foregroundStyle(.secondary)
                Spacer()
                Button("Cancel") {
                    composerText = ""
                    composing = false
                }
                Button("Comment", action: save)
                    .buttonStyle(.kitPrimary)
                    .disabled(!canSave)
            }
        }
        .padding(12)
    }

    static let closedNote = "Comments can't be added now; your text is kept."

    var canSave: Bool {
        onComment != nil && !saving && !isSavingInHost && !composerText.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }

    private var isSavingInHost: Bool { isHostSaving?() ?? false }

    private func save() {
        ComposedText.commit()
        guard canSave else { return }
        if let refusal = SelectionCommentCheck.refusal(openedOn: composeContentID, current: contentID) {
            composeError = refusal
            return
        }
        guard let onComment else {
            composeError = Self.closedNote
            return
        }
        let (body, range, opening) = (composerText, composeRange, composeID)
        saving = true
        Task {
            let saved = await onComment(body, range)
            if saved, isHostSaving == nil, composerText == body { composerText = "" }
            switch SelectionCommentSave.next(saved: saved, stillSaving: isSavingInHost, text: composerText,
                                             sameComposer: composeID == opening) {
            case .close: composing = false
            case .stay(let error): composeError = error
            }
            saving = false
        }
    }
}
