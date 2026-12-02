import SwiftUI
import WatchtowerCore

/// The filter row above both Jira board lists (Connections → Jira → Boards
/// and the add-site board choice): a search over board name and project key,
/// All / Selected, and a site menu once more than one site is listed. It only
/// edits `filter`; the list applies it (`JiraBoardFilter.apply`) against its
/// own pinned snapshot of the selection.
struct JiraBoardFilterBar: View {
    @Binding var filter: JiraBoardFilter
    let sites: [JiraAccount]

    /// One site needs no site menu: every board is on it.
    static func showsSiteMenu(siteCount: Int) -> Bool { siteCount > 1 }

    /// A row names its site only when the list spans several sites.
    static func showsSiteColumn(filter: JiraBoardFilter, siteCount: Int) -> Bool {
        filter.accountID == nil && showsSiteMenu(siteCount: siteCount)
    }

    var body: some View {
        HStack(spacing: Spacing.medium) {
            search
            KitSegmentedPicker(title: "Boards shown", selection: $filter.selectedOnly, segments: [
                KitSegment(value: false, title: "All"),
                KitSegment(value: true, title: "Selected")
            ])
            .fixedSize()
            if Self.showsSiteMenu(siteCount: sites.count) {
                siteMenu
            }
        }
    }

    private var search: some View {
        HStack(spacing: Spacing.compact) {
            Image(systemName: "magnifyingglass")
                .font(.caption)
                .foregroundStyle(.secondary)
            SearchField(text: $filter.query, placeholder: "Search boards or project keys")
                .frame(height: ListLayout.lineMinHeight)
        }
        .padding(.horizontal, Spacing.regular)
        .padding(.vertical, Spacing.tight)
        .frame(maxWidth: .infinity)
        .background(Fill.card, in: RoundedRectangle(cornerRadius: Radius.control, style: .continuous))
    }

    private var siteMenu: some View {
        Menu {
            Toggle("All sites", isOn: siteBinding(nil))
            ForEach(sites) { site in
                Toggle(site.displayName, isOn: siteBinding(Int64(site.id)))
            }
        } label: {
            MenuLabel(
                text: siteTitle, systemImage: "globe",
                color: filter.accountID == nil ? .secondary : Color.accentColor
            )
        }
        .menuStyle(.button)
        .buttonStyle(.plain)
        .menuIndicator(.hidden)
        .fixedSize()
    }

    /// The chosen site's name; All sites when none is chosen (or the chosen
    /// one is no longer listed).
    private var siteTitle: String {
        guard let id = filter.accountID, let site = sites.site(id: id) else { return "All sites" }
        return site.displayName
    }

    private func siteBinding(_ id: Int64?) -> Binding<Bool> {
        Binding(get: { filter.accountID == id }, set: { if $0 { filter.accountID = id } })
    }
}

/// Shown in place of the rows when boards exist but none passes the filter.
struct JiraBoardNoMatchRow: View {
    let query: String
    let onClear: () -> Void

    /// The query as matched (trimmed); with no text the filters alone hid
    /// every board (Selected with none selected, or a site with no boards).
    static func message(for query: String) -> String {
        let text = query.trimmingCharacters(in: .whitespacesAndNewlines)
        return text.isEmpty ? "No boards match these filters." : "No boards match \"\(text)\"."
    }

    var body: some View {
        HStack(spacing: Spacing.regular) {
            Text(Self.message(for: query))
                .foregroundStyle(.secondary)
            Button("Clear", action: onClear)
                .buttonStyle(.kitSecondary)
                .controlSize(.small)
        }
        .frame(maxWidth: .infinity)
        .padding(.vertical, Spacing.large)
    }
}
