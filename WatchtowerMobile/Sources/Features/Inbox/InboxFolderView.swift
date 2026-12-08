import SwiftUI
import WatchtowerInterface

/// One folder pushed on the Inbox stack (`InboxRoute.folder`; mockups §1 Owner folder, §3 Needs approval, §6 Empty
/// folder and Older cards): the root's list with the folder's filter fixed (Inbox redesign mockup final.html §5) —
/// its subfolders as flat rows, then Waiting for you, Today and Earlier, and the line counting the cards that
/// stayed on the Mac; with nothing in it, it says where its cards come from. An approval's row opens its decision
/// card, as the Mac's list does.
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
        .pushedTitle(center.feed?.folders.first { $0.id == folderID }?.title ?? "")
        .inboxTuneButton(folderID: center.feed == nil ? nil : folderID)
    }

    /// The list the route draws: the folder's filter, as the root's menu chooses it. A folder never folds its older
    /// rows (the Older fold is All's alone).
    static func list(
        feed: Feed, folderID: Int64, hidden: InboxHiddenRows, now: Date, expanding: Set<String>, earlierFolded: Bool
    ) -> InboxPhoneList {
        InboxPhoneList(
            feed: feed, filter: .folder(folderID), hidden: hidden, now: now, expanding: expanding, earlierFolded: earlierFolded,
            olderOpen: false
        )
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
                    ForEach(subfolders, id: \.folder.id) { InboxFolderLink(row: $0) }
                    let list = Self.list(
                        feed: feed, folderID: folderID, hidden: center.hidden, now: inputs.now,
                        expanding: InboxThreadFolds.expanding(threadFolds, feedIDs: Set(feed.cards.map(\.id))), earlierFolded: earlierFolded
                    )
                    InboxListView(
                        center: center, feed: feed, list: list, inputs: inputs, earlierFolded: $earlierFolded, threadFolds: $threadFolds,
                        olderOpen: .constant(false), showsEmpty: subfolders.isEmpty
                    )
                    if let older = model.olderLine {
                        InboxFootnote(text: older)
                    }
                }
                .padding(.horizontal, Spacing.small)
                .padding(.bottom, Spacing.large)
            }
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
