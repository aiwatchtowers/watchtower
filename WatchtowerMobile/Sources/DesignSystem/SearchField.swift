import SwiftUI

/// A search field drawn in the screen (the board's #1781, the Chats tab root's, whose navigation bar is hidden — three
/// tabs spec §4): the glass, the field, and ✕ to clear it while it holds text.
struct SearchField: View {
    let prompt: String
    @Binding var query: String

    var body: some View {
        let field = RoundedRectangle(cornerRadius: Radius.pill, style: .continuous)
        HStack(spacing: Spacing.small) {
            Image(systemName: "magnifyingglass").foregroundStyle(.secondary)
            TextField(prompt, text: $query)
                .font(TypeScale.rowTitle)
                .textInputAutocapitalization(.never)
                .autocorrectionDisabled()
                .submitLabel(.search)
                .frame(minHeight: PhoneMetrics.minTouch)
            if !query.isEmpty {
                Button {
                    query = ""
                } label: {
                    Image(systemName: "xmark.circle.fill")
                        .foregroundStyle(.secondary)
                        .frame(width: PhoneMetrics.minTouch, height: PhoneMetrics.minTouch)
                        .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .accessibilityLabel("Clear search")
            }
        }
        .padding(.leading, Spacing.medium)
        .background(Fill.card, in: field)
        .overlay(field.strokeBorder(Stroke.hairlineColor, lineWidth: Stroke.hairline))
    }
}
