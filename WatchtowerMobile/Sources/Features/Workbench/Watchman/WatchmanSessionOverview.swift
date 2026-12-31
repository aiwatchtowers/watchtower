import SwiftUI
import WatchtowerInterface
import WatchtowerKit

/// The session's screen while Watchman has it (spec 6.1): the goal card, the row to the chat, and the newest lines of
/// the journal. It starts no chat.
struct WatchmanSessionOverview: View {
    let model: WatchmanSessionViewModel
    let replica: WorkbenchReplicaModel
    let open: (WatchmanRoute) -> Void

    private var session: TerminalSessionState? { replica.snapshot.session(model.sessionID) }

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: Spacing.regular) {
                if let record = model.record {
                    WatchmanStatusPanel(record: record, session: session) { open(.progress) }
                }
                WatchmanChatRow { open(.chat) }
                WatchmanLatestJournalCard(journal: model.record?.journal)
            }
            .padding(.horizontal, Spacing.large)
            .padding(.vertical, Spacing.regular)
        }
        .navigationTitle(WatchmanPhoneText.watchmanAccessibility)
        .navigationBarTitleDisplayMode(.inline)
        .toolbar {
            ToolbarItem(placement: .principal) {
                WatchmanScreenTitle(session: model.sessionID, title: session?.title, since: model.record?.since)
            }
        }
    }
}

/// The row that opens the chat with Watchman.
struct WatchmanChatRow: View {
    let open: () -> Void

    var body: some View {
        Button(action: open) {
            HStack(spacing: Spacing.regular) {
                WatchmanShield(size: PhoneMetrics.watchmanMessageAvatar).accessibilityHidden(true)
                Text(WatchmanPhoneText.chatWithWatchman).font(TypeScale.rowEmphasis)
                Spacer(minLength: 0)
                Image(systemName: "chevron.right").font(TypeScale.meta).foregroundStyle(.tertiary).accessibilityHidden(true)
            }
            .card()
            .frame(minHeight: PhoneMetrics.minTouch)
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .accessibilityLabel(WatchmanPhoneText.chatWithWatchman)
    }
}

/// "Latest in the journal": the session's newest journal lines (`WatchmanLatestJournal`).
struct WatchmanLatestJournalCard: View {
    let journal: [WatchmanProgress.Event]?

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.compact) {
            Text(WatchmanPhoneText.latestInJournal)
                .font(TypeScale.meta.weight(.semibold))
                .foregroundStyle(.secondary)
                .padding(.horizontal, Spacing.small)
                .accessibilityAddTraits(.isHeader)
            latest.card()
        }
    }

    @ViewBuilder private var latest: some View {
        switch WatchmanLatestJournal(journal) {
        case let .line(text):
            Text(text).font(TypeScale.meta).foregroundStyle(.secondary)
        case let .events(events):
            VStack(alignment: .leading, spacing: Spacing.regular) {
                ForEach(Array(events.enumerated()), id: \.offset) { index, event in
                    if index > 0 { CardRowDivider() }
                    HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
                        Text(event.at.formatted(date: .omitted, time: .shortened))
                            .monospacedDigit()
                            .foregroundStyle(.secondary)
                            .fixedSize()
                        Text(event.text).fixedSize(horizontal: false, vertical: true)
                    }
                    .font(TypeScale.meta)
                    .accessibilityElement(children: .combine)
                }
            }
        }
    }
}
