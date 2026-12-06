import SwiftUI
import WatchtowerCore

/// Home's links line (Inbox redesign spec §5, C4): under the blocks, one
/// quiet line — Briefing · Day plan · Catch-Up · Digests, the ones whose tab
/// is visible, then Learn Watchtower while Home's Learn block is hidden
/// (every card seen), which opens the full card list (See all). A link's
/// status ("ready 08:12", "new recap") is its tooltip. A failed read says
/// so; the links still open their tabs.
struct LinksZoneView: View {
    let links: [HomeLinkRow]
    let failed: Bool
    /// nil leaves Learn Watchtower out (the block shows, or the catalog
    /// failed or is empty; `HomeContent.linksLearn`).
    var learn: LearnSelection?
    var learnActions: LearnZoneActions = .none
    let onLink: (HomeLink) -> Void
    @State private var showsLearn = false

    static let learnTitle = "Learn Watchtower"

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            HStack(spacing: Spacing.small) {
                ForEach(Array(links.enumerated()), id: \.offset) { index, row in
                    if index > 0 { separator }
                    Button(row.title) { onLink(row.link) }
                        .help(row.status ?? "")
                }
                if learn != nil {
                    if !links.isEmpty { separator }
                    Button(Self.learnTitle) { showsLearn = true }
                }
            }
            .buttonStyle(.kitQuiet)
            .controlSize(.small)
            if failed {
                HomeZoneErrorLine(zone: "the links")
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .sheet(isPresented: $showsLearn) {
            if let learn {
                LearnAllSheet(selection: learn, actions: learnActions) { showsLearn = false }
            }
        }
    }

    private var separator: some View {
        Text("·")
            .foregroundStyle(.tertiary)
            .accessibilityHidden(true)
    }
}
