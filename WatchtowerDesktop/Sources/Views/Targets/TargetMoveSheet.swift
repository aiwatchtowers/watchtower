import SwiftUI
import WatchtowerCore

/// **Move to…** from a Targets row (spec 2026-12-20-personal-target-hierarchy,
/// "Targets tab: Move to"): a search over the tree of personal targets the
/// row may go under (`TargetMovePickerModel`), Show closed for done and
/// dismissed folders. Return or a double-click picks the selected row; Esc
/// cancels. `onMove` gets the new parent's id; the write is the caller's
/// (`TargetsViewModel.move`).
struct TargetMoveSheet: View {
    @State var model: TargetMovePickerModel
    let onMove: (Int) -> Void
    @Environment(\.dismiss) private var dismiss
    @FocusState private var searchFocused: Bool
    /// Return reaches both the field's submit and the default button: one
    /// pick only.
    @State private var picked = false

    /// The sheet's width and its list's height.
    static let width: CGFloat = 440
    static let listHeight: CGFloat = 300

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.medium) {
            Text(model.title)
                .font(.title3.weight(.semibold))
                .lineLimit(1)
                .truncationMode(.middle)
            searchField
            list
            HStack(spacing: Spacing.regular) {
                Toggle("Show closed", isOn: $model.showClosed)
                Spacer()
                Button("Cancel") { dismiss() }
                    .buttonStyle(.kitSecondary)
                    .keyboardShortcut(.cancelAction)
                Button("Move") { pick() }
                    .buttonStyle(.kitPrimary)
                    .keyboardShortcut(.defaultAction)
                    .disabled(model.submit() == nil)
            }
        }
        .controlSize(.small)
        .padding(Spacing.page)
        .frame(width: Self.width, alignment: .topLeading)
        .detailBackground()
        .onAppear { searchFocused = true }
        .onExitCommand { dismiss() }
    }

    private var searchField: some View {
        HStack(spacing: Spacing.compact) {
            Image(systemName: "magnifyingglass").foregroundStyle(.secondary)
            TextField("Search targets", text: $model.query)
                .textFieldStyle(.kit)
                .focused($searchFocused)
                .onSubmit { pick() }
                .onKeyPress(.downArrow) {
                    model.moveSelection(by: 1)
                    return .handled
                }
                .onKeyPress(.upArrow) {
                    model.moveSelection(by: -1)
                    return .handled
                }
        }
    }

    private var list: some View {
        let rows = model.rows
        return ScrollViewReader { proxy in
            ScrollView {
                LazyVStack(alignment: .leading, spacing: 0) {
                    ForEach(rows) { row in
                        rowView(row).id(row.id)
                    }
                }
                .padding(Spacing.small)
            }
            .overlay {
                if rows.isEmpty {
                    Text(model.query.isEmpty ? "No other targets" : "No targets match")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
            }
            .frame(height: Self.listHeight)
            .card()
            .onChange(of: model.selection) { _, id in
                if let id { proxy.scrollTo(id) }
            }
        }
    }

    private func rowView(_ row: TargetMovePickerModel.Row) -> some View {
        HStack(spacing: Spacing.compact) {
            Text(row.text)
                .font(.callout.weight(row.isMatch ? .semibold : .regular))
                .lineLimit(1)
                .strikethrough(row.isClosed)
            Spacer(minLength: Spacing.regular)
            if row.isCurrentParent {
                Text("Current")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }
        }
        // The text dims, never the selection behind it.
        .opacity(row.isPickable && !row.isClosed ? 1 : 0.5)
        .padding(.leading, CGFloat(min(row.depth, 6)) * Spacing.large)
        .padding(.horizontal, Spacing.regular)
        .frame(minHeight: ListLayout.rowMinHeight)
        .kitRow(isSelected: model.selection == row.id)
        .contentShape(Rectangle())
        // A click selects at once; the second click of a double-click picks.
        .onTapGesture {
            if row.isPickable { model.selection = row.id }
        }
        .simultaneousGesture(TapGesture(count: 2).onEnded {
            guard row.isPickable else { return }
            model.selection = row.id
            pick()
        })
        .accessibilityAddTraits(model.selection == row.id ? [.isButton, .isSelected] : .isButton)
    }

    /// Return, a double-click or Move: the selection, when it can be picked.
    private func pick() {
        guard !picked, let parent = model.submit() else { return }
        picked = true
        dismiss()
        onMove(parent)
    }
}
