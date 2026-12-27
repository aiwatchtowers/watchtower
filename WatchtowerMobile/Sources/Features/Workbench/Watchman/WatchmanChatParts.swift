import SwiftUI
import ChatUI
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

/// The Watchman screen's header with the model of the next turn in its menu (#3691); plain while there is no chat or it
/// is shut.
struct WatchmanTitleMenu<Title: View>: View {
    let chat: InboxTuneSession?
    @ViewBuilder let title: () -> Title

    var body: some View {
        if let chat, case .chat = chat.content {
            ChatTitleMenuButton(routing: chat.routing, composer: chat.composer, offersProject: false, title: title)
        } else {
            title()
        }
    }
}

/// One message of Watchman's in its chat (#3675 screen B): the shield on the left, and beside it who wrote it and when
/// ("decided" on a decision), the text, and a decision's OK / Correct….
struct WatchmanMessage: View {
    let at: Date
    let isDecision: Bool
    let text: AnyView
    let judge: AnyView?

    /// Around Watchman's own messages; the owner's have their bubble.
    static func frame(record: WatchmanSession?, feedback: WatchmanFeedbackModel) -> (ChatFeed.Message, AnyView) -> AnyView? {
        let judge = WatchmanJudgeRow.accessory(record: record, feedback: feedback)
        return { message, text in
            guard message.role == "assistant" else { return nil }
            let isDecision = record?.goal?.decision(messageID: message.id) != nil
            return AnyView(Self(at: message.createdAt, isDecision: isDecision, text: text, judge: judge(message.id)))
        }
    }

    var body: some View {
        HStack(alignment: .top, spacing: Spacing.regular) {
            // The name beside it says the same to VoiceOver.
            WatchmanShield(size: PhoneMetrics.watchmanMessageAvatar).accessibilityHidden(true)
            VStack(alignment: .leading, spacing: Spacing.tight) {
                (Text(WatchmanPhoneText.watchmanAccessibility).fontWeight(.semibold).foregroundStyle(PhoneTone.purple.color)
                    + Text(WatchmanPhoneText.messageFacts(at: at, isDecision: isDecision)).foregroundStyle(.secondary))
                    .font(TypeScale.meta)
                text
                judge
            }
        }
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
