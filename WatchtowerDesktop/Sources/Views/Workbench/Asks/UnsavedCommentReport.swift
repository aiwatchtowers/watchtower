import SwiftUI
import WatchtowerCore

/// Tells `OwnerAsksViewModel` while a comment field of the review screen holds text nobody saved
/// (`hasUnsavedComment`). It goes on the view whose life is the text's own: the editor where closing the editor
/// drops the text, the host where the text outlives its composer (a document's margin comment).
private struct UnsavedCommentReport: ViewModifier {
    let askID: Int64
    let holdsText: Bool
    let asks: OwnerAsksViewModel
    @State private var field = UUID()

    /// What the field reports: a change of either part reports again.
    private struct Report: Equatable {
        let askID: Int64
        let holdsText: Bool
    }

    func body(content: Content) -> some View {
        content
            .onAppear { send(holdsText) }
            .onChange(of: Report(askID: askID, holdsText: holdsText)) { send(holdsText) }
            .onDisappear { send(false) }
    }

    private func send(_ holdsText: Bool) {
        asks.reportUnsavedComment(askID: askID, field: field, holdsText: holdsText)
    }
}

extension View {
    /// `text` is what the field holds for `askID`; `saved` the comment it was opened on, which is not unsaved while
    /// unchanged. Spaces and line breaks alone are no text. A discussion's composer does not use this: its words
    /// are in `SpecReviewModel.threadDrafts`, and are counted there while a screen of the ask is open.
    func reportsUnsavedComment(_ text: String, saved: String = "", askID: Int64, to asks: OwnerAsksViewModel) -> some View {
        let text = text.trimmingCharacters(in: .whitespacesAndNewlines)
        let holdsText = !text.isEmpty && text != saved.trimmingCharacters(in: .whitespacesAndNewlines)
        return modifier(UnsavedCommentReport(askID: askID, holdsText: holdsText, asks: asks))
    }
}
