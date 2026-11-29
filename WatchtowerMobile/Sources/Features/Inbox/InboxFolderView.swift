import SwiftUI
import WatchtowerInterface

/// One folder pushed on the Inbox stack (`InboxRoute.folder`; mockups §1 Owner folder, §3 Needs approval, §6 Empty
/// folder and Older cards). An owner folder is the root's list with the folder's filter fixed (Inbox redesign
/// mockup final.html §5): its subfolders as flat rows, then Waiting for you, Today and Earlier, and the line
/// counting the cards that stayed on the Mac; with nothing in it, it says where its cards come from. Needs
/// approval keeps its decision cards (mockup §3), each with Approve and Reject in place.
struct InboxFolderView: View {
    let center: InboxCenter
    let folderID: Int64
    let inputs: InboxInputs
    @AppStorage(InboxPhoneList.earlierFoldedKey) private var earlierFolded = true
    @AppStorage(InboxThreadFolds.key) private var threadFolds = ""

    var body: some View {
        Group {
            if let feed = center.feed {
                content(feed)
            } else {
                Color.clear
            }
        }
        .navigationTitle(center.feed?.folders.first { $0.id == folderID }?.title ?? "")
        .navigationBarTitleDisplayMode(.large)
    }

    /// The list the route draws: the folder's filter, as the root's menu chooses it.
    static func list(
        feed: Feed, folderID: Int64, hidden: InboxHiddenRows, now: Date, expanding: Set<String>, earlierFolded: Bool
    ) -> InboxPhoneList {
        InboxPhoneList(feed: feed, filter: .folder(folderID), hidden: hidden, now: now, expanding: expanding, earlierFolded: earlierFolded)
    }

    /// Needs approval draws its decision cards rather than the list.
    static func drawsDecisionCards(feed: Feed, folderID: Int64) -> Bool {
        feed.folders.first { $0.id == folderID }?.kind == .approvals
    }

    @ViewBuilder
    private func content(_ feed: Feed) -> some View {
        let model = InboxFolderModel(
            feed: feed, folderID: folderID, platform: .phone, hidden: center.hidden, now: inputs.now, grants: inputs.grants,
            blocksReadable: InboxCardDocument.readable
        )
        let subfolders = Self.children(of: folderID, in: InboxRootModel(feed: feed, platform: .phone).rows)
        if let empty = model.empty, subfolders.isEmpty {
            VStack(spacing: Spacing.regular) {
                Text(empty.title).font(TypeScale.screenTitle)
                Text(empty.body).font(TypeScale.rowTitle).foregroundStyle(.secondary)
            }
            .multilineTextAlignment(.center)
            .padding(.horizontal, Spacing.wide)
            .frame(maxWidth: .infinity, maxHeight: .infinity)
        } else {
            ScrollView {
                VStack(alignment: .leading, spacing: 0) {
                    if Self.drawsDecisionCards(feed: feed, folderID: folderID) {
                        decisions(model)
                    } else {
                        ForEach(subfolders, id: \.folder.id) { InboxFolderLink(row: $0) }
                        let list = Self.list(
                            feed: feed, folderID: folderID, hidden: center.hidden, now: inputs.now,
                            expanding: InboxThreadFolds.expanding(threadFolds, feedIDs: Set(feed.cards.map(\.id))), earlierFolded: earlierFolded
                        )
                        InboxListView(
                            center: center, feed: feed, list: list, inputs: inputs, earlierFolded: $earlierFolded, threadFolds: $threadFolds
                        )
                    }
                    if let older = model.olderLine {
                        InboxFootnote(text: older)
                    }
                }
                .padding(.horizontal, Spacing.small)
                .padding(.bottom, Spacing.large)
            }
        }
    }

    /// Needs approval's cards (mockup §3), under Waiting for you / Today / Earlier when there is more than one group.
    @ViewBuilder
    private func decisions(_ model: InboxFolderModel) -> some View {
        if model.sections.count > 1 {
            ForEach(model.sections, id: \.title) { section in
                SectionHeader(section.title)
                InboxCardList(center: center, cards: section.cards, inputs: inputs, showsPreview: true)
            }
        } else {
            InboxCardList(center: center, cards: model.cards, inputs: inputs, showsPreview: true)
        }
    }

    /// The folder's own row in the root's tree, and so its subfolders (three levels drawn).
    static func children(of id: Int64, in rows: [InboxFolderRow]) -> [InboxFolderRow] {
        for row in rows {
            if row.folder.id == id { return row.children }
            let found = children(of: id, in: row.children)
            if !found.isEmpty { return found }
        }
        return []
    }
}
