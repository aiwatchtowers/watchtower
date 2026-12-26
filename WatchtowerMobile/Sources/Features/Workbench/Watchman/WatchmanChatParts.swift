import SwiftUI
import ChatWire
import WatchtowerKit

/// The Watchman screen's header: the shield, "Watchman", and the session's number, title and time under it.
struct WatchmanScreenTitle: View {
    let session: Int64
    let title: String?
    let since: Date?

    var body: some View {
        // The time is in minutes: the header follows them without a new record.
        TimelineView(.periodic(from: .now, by: 60)) { context in
            HStack(spacing: Spacing.regular) {
                WatchmanShield(size: PhoneMetrics.watchmanAvatar)
                VStack(alignment: .leading, spacing: 0) {
                    Text(WatchmanPhoneText.watchmanAccessibility).font(.headline)
                    Text(WatchmanPhoneText.sessionLine(session, title: title, since: since, now: context.date))
                        .font(.caption)
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                }
            }
            .accessibilityElement(children: .combine)
            .accessibilityAddTraits(.isHeader)
        }
    }
}

/// Who wrote a message of the Watchman chat: the shield, "Watchman", its time, and "decided" on a decision.
struct WatchmanMessageHeader: View {
    let at: Date
    let isDecision: Bool

    /// Over Watchman's own messages; the owner's have their bubble.
    static func header(record: WatchmanSession?) -> (ChatFeed.Message) -> AnyView? {
        { message in
            guard message.role == "assistant" else { return nil }
            let isDecision = record?.goal?.decision(messageID: message.id) != nil
            return AnyView(Self(at: message.createdAt, isDecision: isDecision))
        }
    }

    var body: some View {
        HStack(spacing: Spacing.regular) {
            WatchmanShield(size: PhoneMetrics.watchmanMessageAvatar)
            Text(WatchmanPhoneText.watchmanAccessibility).fontWeight(.semibold).foregroundStyle(PhoneTone.purple.color)
                + Text(WatchmanPhoneText.messageFacts(at: at, isDecision: isDecision)).foregroundStyle(.secondary)
        }
        .font(TypeScale.meta)
        // The feed's gap between its items is for separate messages; this line belongs to the one under it.
        .padding(.bottom, -Spacing.regular)
        .accessibilityElement(children: .combine)
    }
}

/// The newest lines of the session's journal. The tower not sending one (an older tower, a failed read) and an empty
/// day are two different lines.
enum WatchmanLatestJournal: Equatable {
    case events([WatchmanProgress.Event])
    case line(String)

    static let limit = 3

    init(_ journal: [WatchmanProgress.Event]?) {
        guard let journal else {
            self = .line(WatchmanPhoneText.journalUnavailable)
            return
        }
        self = journal.isEmpty
            ? .line(WatchmanPhoneText.noEvents) : .events(Array(journal.sorted { $0.at > $1.at }.prefix(Self.limit)))
    }
}

/// The Watchman chat before its first message (#3675 screen C): the journal's newest lines and what one can say here.
struct WatchmanChatIntro: View {
    let journal: [WatchmanProgress.Event]?

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: Spacing.compact) {
                Text(WatchmanPhoneText.latestInJournal)
                    .font(TypeScale.meta.weight(.semibold))
                    .foregroundStyle(.secondary)
                    .padding(.horizontal, Spacing.small)
                    .accessibilityAddTraits(.isHeader)
                latest.card()
                hint.padding(.top, Spacing.hero)
            }
            .padding(.horizontal, Spacing.large)
            .padding(.vertical, Spacing.regular)
        }
        .scrollDismissesKeyboard(.interactively)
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

    private var hint: some View {
        VStack(spacing: Spacing.cozy) {
            Image(systemName: WatchmanShield.symbol)
                .font(.system(size: PhoneMetrics.outcomeSymbol))
                .foregroundStyle(PhoneTone.purple.color)
                .accessibilityHidden(true)
            Text(WatchmanPhoneText.chatHint)
                .font(.subheadline)
                .foregroundStyle(.secondary)
                .multilineTextAlignment(.center)
        }
        .frame(maxWidth: .infinity)
    }
}
