import SwiftUI
import WatchtowerKit

// Now's parts on the Inbox root (three tabs spec §2): `InboxRootScreen` builds one `NowModel` per tick and hands it
// to each (Working alone builds its own on its 1 s clock); none owns a stack, a title or a pull-to-refresh, and the
// Inbox stack carries their destinations (`NowStackScreen`).

extension NowModel {
    /// Now's model of the hub on screen at `now`, as every part reads it.
    @MainActor
    static func live(_ env: AppEnvironment, linking: LinkingViewModel, now: Date) -> NowModel {
        let session = env.activeSession
        let replica = env.workbenchReplica
        return NowModel(
            snapshot: replica.snapshot, linked: env.linkedDevice != nil, now: now,
            backlog: session.outboxBacklog,
            macName: NowHubName.of(links: linking.links, hubID: session.hubID, hubName: session.hubName),
            seenEnded: env.endedSeen.seen(hubID: session.hubID),
            // The badge's own source: the tab's count and the rows agree.
            typing: replica.typing,
            answering: env.askAnswerer.isSending
        )
    }
}

/// What sits above Waiting for you, in order (the hub switcher and the freshness line are the Inbox's header row):
/// the Relay banner and the refused Macs' rows, Waiting to send and Not delivered, the background-AI line, the usage line. Owns the
/// Relay banner's subscription sheet.
struct NowTopBlocks: View {
    enum Block: Hashable {
        case relayBanner, outbox, backgroundAI, usage
    }

    /// Not delivered's link scroll id: its own while the Inbox list's line holds the route's (one view per id),
    /// else the route's, so a fold's scroll finds the link (review round 2).
    static func notDeliveredScrollID(inboxShowsLine: Bool) -> AnyHashable {
        inboxShowsLine ? AnyHashable("now.notDelivered") : AnyHashable(InboxRoute.notDelivered)
    }

    /// The Relay banner above Waiting to send (Phase 1's row stays where it is).
    static let blocks: [Block] = [.relayBanner, .outbox, .backgroundAI, .usage]

    @Environment(AppEnvironment.self) private var env
    @State private var showsSubscription = false
    private let model: NowModel
    /// A banner to show in place of the live one (the screenshot tour's frames); its actions do nothing.
    private let banner: RelayBannerModel?
    /// Term rows to show in place of the live ones (the screenshot tour's frames).
    private let termRows: [NowTermRow]?
    /// The Inbox list below draws its own Not delivered line (`InboxRootScreen.showsNotDeliveredLine`).
    private let inboxNotDelivered: Bool

    init(model: NowModel, banner: RelayBannerModel? = nil, termRows: [NowTermRow]? = nil, inboxNotDelivered: Bool = false) {
        self.model = model
        self.banner = banner
        self.termRows = termRows
        self.inboxNotDelivered = inboxNotDelivered
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            ForEach(Self.blocks, id: \.self) { block in
                switch block {
                case .relayBanner:
                    NowRelayBanner(override: banner, termRowsOverride: termRows) { showsSubscription = true }
                case .outbox:
                    if let outbox = model.outbox {
                        NowOutboxGroup(rows: outbox, inboxNotDelivered: inboxNotDelivered)
                    }
                case .backgroundAI:
                    // The Mac's background AI is paused or off (#1886); the phone cannot allow it, so no button.
                    if let line = BackgroundAIConsentCopy.phoneLine(env.activeSession.heartbeat?.backgroundAI) {
                        Text(line)
                            .font(TypeScale.meta)
                            .foregroundStyle(PhoneTone.secondary.color)
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .padding(.vertical, Spacing.small)
                    }
                case .usage:
                    UsageInboxLine()
                }
            }
        }
        .sheet(isPresented: $showsSubscription) {
            RelaySubscriptionSheet { showsSubscription = false }
        }
    }
}

/// Waiting for you's own cards (mockup 1, #1785): each row a card with its quick answers, then "N more on your
/// tower". Nothing when nothing waits: the Inbox root draws one empty line for this list and Needs approval.
struct NowWaitingCards: View {
    @Environment(AppEnvironment.self) private var env
    @State private var answerError: String?
    /// Retries of an ask's undelivered answer under way, by its outbox row.
    @State private var retrying: Set<String> = []
    let model: NowModel

    init(model: NowModel) {
        self.model = model
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            VStack(spacing: Spacing.regular) {
                ForEach(model.waitingForYou) { row in
                    NowWaitingCard(
                        row: row, isRetrying: isRetrying(row.answer), onPick: { pick(row, $0) },
                        onRetry: { retry(row.answer) }, onDismiss: { dismiss(row.answer) })
                }
            }
            if model.waitingMore > 0 {
                Text("\(model.waitingMore) more on your tower")
                    .font(TypeScale.meta)
                    .foregroundStyle(.secondary)
                    .padding(.horizontal, Spacing.small)
                    .padding(.top, Spacing.compact)
            }
        }
        .alert("Couldn't send", isPresented: Binding(get: { answerError != nil }, set: { if !$0 { answerError = nil } })) {
            Button("OK", role: .cancel) {}
        } message: {
            Text(answerError ?? "")
        }
    }

    private func isRetrying(_ answer: NowAnswer) -> Bool {
        guard let rowID = answer.retryRowID else { return false }
        return retrying.contains(rowID)
    }

    /// **Retry** on an undelivered answer, or on a refusal a resend can get past: the outbox writes it again at the end
    /// of the queue (the Not delivered list's path); a second press while it runs does nothing, a failure says why in
    /// the alert.
    private func retry(_ answer: NowAnswer) {
        guard let rowID = answer.retryRowID, retrying.insert(rowID).inserted else { return }
        let session = env.activeSession
        Task {
            do {
                try await session.retry(actionID: rowID)
            } catch {
                answerError = NotDeliveredModel.retryErrorText(error)
            }
            retrying.remove(rowID)
        }
    }

    /// **Dismiss** on a refusal a resend cannot help: the row goes (the ask form's Dismiss, the draft stays), so the
    /// ask's options come back; a failure says why in the alert.
    private func dismiss(_ answer: NowAnswer) {
        guard let rowID = answer.dismissRowID,
              let row = env.workbenchReplica.snapshot.pending.first(where: { $0.id == rowID }) else { return }
        do {
            try env.askAnswerer.dismiss(row)
        } catch {
            answerError = error.localizedDescription
        }
    }

    /// A one-tap answer: the pick goes into the ask's draft and is sent as
    /// the full form would send it (the workchat's path).
    private func pick(_ row: NowWaitingRow, _ option: InlineAskOption) {
        let replica = env.workbenchReplica
        guard case let .ask(askID) = row.id,
              let ask = replica.snapshot.asks.first(where: { $0.id == askID }), let quick = ask.quick else { return }
        env.askDrafts.update(askID) { $0.picks[quick.questionID] = AskQuestionPick(labels: [option.label]) }
        Task {
            do {
                _ = try await env.askAnswerer.send(ask)
            } catch {
                answerError = BoardWriteText.sendError(error)
            }
        }
    }
}

/// Working (mockup 1): the live working sessions with their timers, one card of flat rows split by hairlines. Its
/// own 1 s clock — the only one on the Inbox root — so the timers tick without re-rendering the rest. Nothing when
/// no session works.
struct NowWorkingList: View {
    @Environment(AppEnvironment.self) private var env
    @Environment(LinkingViewModel.self) private var linking
    /// How far the clock runs ahead of the real one (the screenshot tour's next-meeting frame).
    let clockOffset: TimeInterval

    var body: some View {
        TimelineView(.periodic(from: .now, by: 1)) { context in
            let model = NowModel.live(env, linking: linking, now: context.date.addingTimeInterval(clockOffset))
            if !model.working.isEmpty {
                VStack(alignment: .leading, spacing: 0) {
                    SectionHeader("Working", count: model.working.count, style: .title)
                    rows(model.working)
                }
            }
        }
    }

    private func rows(_ working: [NowWorkingRow]) -> some View {
        VStack(spacing: 0) {
            ForEach(Array(working.enumerated()), id: \.element.id) { index, row in
                if index > 0 {
                    CardRowDivider()
                }
                RouteLink(SessionRoute(id: row.id)) {
                    FlatRow(icon: .session(tone: .green, isRing: false), title: row.title, titleLineLimit: 1, insets: EdgeInsets()) {
                        Text(row.meta)
                    } trailing: {
                        if let time = row.time {
                            Text(time).font(TypeScale.time).foregroundStyle(.tertiary)
                        }
                    }
                    .accessibilityElement(children: .combine)
                }
                .buttonStyle(.plain)
                .openedRow(SessionRoute(id: row.id), in: .inbox)
            }
        }
        .card(padding: EdgeInsets(top: Spacing.small, leading: Spacing.medium, bottom: Spacing.small, trailing: Spacing.medium))
    }
}

/// Ended (#1785): the sessions that stopped, finished or failed in the last 24 h, under the header with **Clear**.
/// Nothing when none is left unseen.
struct NowEndedList: View {
    @Environment(AppEnvironment.self) private var env
    let model: NowModel
    /// When **Clear** and **Seen** mark a row seen.
    let now: Date

    var body: some View {
        if !model.ended.isEmpty {
            VStack(alignment: .leading, spacing: 0) {
                NowEndedHeader(count: model.ended.count) {
                    env.endedSeen.markSeen(model.endedKeys, hubID: env.activeSession.hubID, now: now)
                }
                VStack(spacing: Spacing.regular) {
                    ForEach(model.ended) { row in
                        NowEndedCard(row: row) { markSeen(row) }
                    }
                }
            }
        }
    }

    /// **Seen** on an ended row: it leaves the Inbox on this phone until the session ends again.
    private func markSeen(_ row: NowWaitingRow) {
        guard let key = row.endedKey else { return }
        env.endedSeen.markSeen(key, hubID: env.activeSession.hubID, now: now)
    }
}

/// The next meeting as a calendar row (mockup 1), tap for the event, with
/// Record under it only within ten minutes of its start (#1785).
struct NextMeetingRow: View {
    let card: NextMeetingCardModel

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            RouteLink(card.id) {
                CalendarRow(model: card.row)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .openedRow(card.id, in: .inbox)
            if card.showsRecord {
                MeetingRecordButton(card: card)
            }
        }
    }
}

/// The Relay banner over the live state: the hub's row from `LinkingViewModel.links` (memory, refreshed by every route
/// write). A clock only while an outage can show, and a minute's change needs no faster tick than this.
private struct NowRelayBanner: View {
    @Environment(AppEnvironment.self) private var env
    @Environment(LinkingViewModel.self) private var linking
    let override: RelayBannerModel?
    let termRowsOverride: [NowTermRow]?
    let openSubscription: () -> Void
    @State private var isPressing = false
    /// Per hub: a request refused before anything reached the hub's row.
    @State private var refused: [String: TransportRequestRefusal] = [:]
    /// S59's **Forget This Mac** asks first, as Settings → Macs does.
    @State private var forgetting: String?

    var body: some View {
        content
            .confirmationDialog(
                forgetAsk?.title ?? "", isPresented: Binding(get: { forgetting != nil }, set: { if !$0 { forgetting = nil } }),
                titleVisibility: .visible, presenting: forgetAsk
            ) { ask in
                Button(ask.button, role: .destructive) {
                    Task { await linking.forget(ask.hubID) }
                }
            } message: { ask in
                Text(ask.message)
            }
    }

    private var forgetAsk: MacsModel.Ask? {
        guard let forgetting else { return nil }
        let name = linking.links.first { $0.hubID == forgetting }?.link.macName ?? ""
        return MacsModel.Ask(forgetting: forgetting, name: name)
    }

    @ViewBuilder private var content: some View {
        let session = env.activeSession
        if RelayBannerModel.needsClock(route: session.route, unansweredSince: session.relayUnansweredSince) {
            TimelineView(.periodic(from: .now, by: 5)) { context in
                card(now: context.date)
            }
        } else {
            card(now: .now)
        }
    }

    @ViewBuilder
    private func card(now: Date) -> some View {
        let model = model(now: now)
        if let model {
            RelayBannerCard(model: model, isPressing: isPressing, onPress: press)
                .padding(.top, Spacing.regular)
        }
        ForEach(termRows(banner: model, now: now)) { row in
            NowTermRowView(row: row)
                .padding(.top, Spacing.regular)
        }
    }

    /// S61: the refused Macs' rows (the screenshot tour's override shows its own).
    private func termRows(banner: RelayBannerModel?, now: Date) -> [NowTermRow] {
        if let termRowsOverride { return termRowsOverride }
        guard override == nil, env.backend != .inMemoryDemo else { return [] }
        return NowTermRow.rows(
            links: linking.links, activeHubID: env.activeSession.hubID, activeBanner: banner,
            hold: env.relayAccount?.termHold ?? .none, now: now)
    }

    private func model(now: Date) -> RelayBannerModel? {
        if let override { return override }
        // The tour's Macs stay on iCloud: the Relay account it borrows shows only on its card (#3353).
        guard env.backend != .inMemoryDemo else { return nil }
        let session = env.activeSession
        let center = env.relayAccount
        let link = linking.links.first { $0.hubID == session.hubID }?.link
        let banner = RelayBannerModel.banner(
            availability: env.relay.availability, phase: center?.phase ?? .checking,
            unconfirmedPurchase: center?.unconfirmed != nil, updateRequired: center?.updateRequired ?? false,
            wasPaying: center?.wasPaying ?? false, route: session.route, relayOnly: relayOnly(link, session),
            hubOnRelayAt: link?.hubOnRelayAt, unansweredSince: session.relayUnansweredSince, request: link?.transportRequest,
            pressRefusal: refused[session.hubID], heartbeat: session.heartbeat,
            macName: NowHubName.of(links: linking.links, hubID: session.hubID, hubName: session.hubName), now: now,
            link: link, termHold: center?.termHold ?? .none
        )
        return banner?.blockingBuys(RelayCardModel.buysBlocked(env.relayDeletion?.state ?? .idle))
    }

    /// A relay-only hub is on a relay route, so an iCloud link never reads its keybox here.
    private func relayOnly(_ link: LinkRecord?, _ session: HubSession) -> Bool {
        guard case .hostedRelay = session.route, let link else { return false }
        return link.isRelayOnly(grant: MacDetailView.grant(of: link, session: session))
    }

    private func press(_ action: RelayBannerModel.Action) {
        guard override == nil, !isPressing else { return }
        let session = env.activeSession
        guard let work = RelayBannerPress.run(
            action, session: session, center: env.relayAccount, deletion: env.relayDeletion, open: openSubscription,
            forget: { forgetting = session.hubID }
        ) else { return }
        isPressing = true
        refused[session.hubID] = nil
        Task {
            refused[session.hubID] = await work.value
            isPressing = false
        }
    }
}

/// A refused Mac's quiet row (S61): its name and the term's line in the secondary tone, opening Apps → Settings →
/// Towers. No button of its own, no divider.
private struct NowTermRowView: View {
    @Environment(AppEnvironment.self) private var env
    let row: NowTermRow

    var body: some View {
        Button { row.open(env.navigation) } label: {
            HStack(spacing: Spacing.medium) {
                VStack(alignment: .leading, spacing: Spacing.tight) {
                    Text(row.title).font(TypeScale.rowTitle).foregroundStyle(.primary)
                    Text(row.line).font(TypeScale.meta).foregroundStyle(row.tone.color)
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                Image(systemName: "chevron.right").font(.footnote).foregroundStyle(.tertiary).accessibilityHidden(true)
            }
            .frame(minHeight: PhoneMetrics.minTouch)
            .contentShape(Rectangle())
            .card()
        }
        .buttonStyle(.plain)
    }
}

/// The banner: its sentence, a second line (the last update, the refusal, the press under way) and its links.
private struct RelayBannerCard: View {
    let model: RelayBannerModel
    let isPressing: Bool
    let onPress: (RelayBannerModel.Action) -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.compact) {
            HStack(spacing: Spacing.compact) {
                if model.busy, model.secondLine == nil {
                    ProgressView().controlSize(.small)
                }
                Text(model.text).font(TypeScale.rowTitle)
            }
            if let line = model.secondLine {
                HStack(spacing: Spacing.compact) {
                    if model.busy {
                        ProgressView().controlSize(.small)
                    }
                    Text(line).font(TypeScale.meta).foregroundStyle(model.secondLineTone.color)
                }
            }
            if !model.actions.isEmpty {
                ViewThatFits(in: .horizontal) {
                    HStack(spacing: Spacing.large) { links }
                    VStack(alignment: .leading, spacing: 0) { links }
                }
                .disabled(isPressing)
            }
        }
        .card()
    }

    private var links: some View {
        ForEach(model.actions, id: \.self) { action in
            Button(model.title(for: action)) { onPress(action) }
                .font(.subheadline.weight(.semibold))
                .foregroundStyle(PhoneTone.accent.color)
                .frame(minHeight: PhoneMetrics.minTouch)
                .contentShape(Rectangle())
                .buttonStyle(.plain)
        }
    }
}

/// The parked feed's row (S58), Waiting to send and the Not delivered row
/// (relay client mockup 5a): the quiet secondary card, the header with the
/// count over the oldest queued actions, then the red row that opens the
/// list. Rows are spaced, never divided.
private struct NowOutboxGroup: View {
    let rows: NowOutboxRows
    var inboxNotDelivered = false

    var body: some View {
        if let parked = rows.parked {
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text(parked.title).font(TypeScale.rowTitle)
                Text(parked.detail).font(TypeScale.meta)
            }
            .foregroundStyle(parked.tone.color)
            .frame(maxWidth: .infinity, alignment: .leading)
            .accessibilityElement(children: .combine)
            .card()
            .padding(.top, Spacing.large)
        }
        if let count = rows.waitingCount {
            SectionHeader(rows.waitingTitle, count: count, style: .title)
            VStack(alignment: .leading, spacing: Spacing.regular) {
                ForEach(rows.queued) { row in
                    VStack(alignment: .leading, spacing: Spacing.tight) {
                        Text(row.summary).font(TypeScale.rowTitle).lineLimit(1)
                        Text(row.time).font(TypeScale.meta).foregroundStyle(.secondary)
                    }
                    .accessibilityElement(children: .combine)
                }
                if let more = rows.moreText {
                    Text(more).font(TypeScale.meta).foregroundStyle(.secondary)
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .card()
        }
        if let text = rows.notDeliveredText {
            RouteLink(InboxRoute.notDelivered) {
                HStack(spacing: Spacing.medium) {
                    Text(text).font(TypeScale.rowTitle).foregroundStyle(PhoneTone.red.color)
                    Spacer(minLength: Spacing.medium)
                    Image(systemName: "chevron.right").font(.footnote).foregroundStyle(.tertiary).accessibilityHidden(true)
                }
                .frame(minHeight: PhoneMetrics.minTouch)
                .contentShape(Rectangle())
                .card(padding: EdgeInsets(top: Spacing.tight, leading: Spacing.medium, bottom: Spacing.tight, trailing: Spacing.medium))
            }
            .buttonStyle(.plain)
            // The Inbox's own Not delivered line opens the same screen and keeps the route as its scroll id while it
            // is drawn; with no line there (only actions outside the Inbox undelivered) this link carries it, so a
            // fold's scroll finds it.
            .openedRow(InboxRoute.notDelivered, in: .inbox, scrollID: NowTopBlocks.notDeliveredScrollID(inboxShowsLine: inboxNotDelivered))
            .padding(.top, rows.waitingCount == nil ? Spacing.large : Spacing.regular)
        }
    }
}

/// The row's text inside a card: the state mark, the title, a mono command line for a permission prompt, the meta
/// line and the age. A tap opens the ask's form or the session.
private struct NowRowLink: View {
    let row: NowWaitingRow

    var body: some View {
        link {
            FlatRow(icon: .state(glyph: row.glyph, tone: row.tone), title: row.title, insets: EdgeInsets()) {
                VStack(alignment: .leading, spacing: Spacing.tight) {
                    if let code = row.code {
                        Text(code).font(TypeScale.code)
                    }
                    Text(row.meta)
                }
            } trailing: {
                Text(row.age).font(TypeScale.time).foregroundStyle(.tertiary)
            }
            .accessibilityElement(children: .combine)
        }
        .buttonStyle(.plain)
    }

    @ViewBuilder
    private func link<Label: View>(@ViewBuilder _ label: () -> Label) -> some View {
        switch row.destination {
        case let .ask(id): RouteLink(AskRoute(id: id), label: label).openedRow(AskRoute(id: id), in: .inbox)
        case let .session(id): RouteLink(SessionRoute(id: id), label: label).openedRow(SessionRoute(id: id), in: .inbox)
        }
    }
}

/// One Waiting-for-you card (mockup 1, #1785): the row, then its answer line — the quick answers as wrapping chips,
/// one **Answer…** chip, or where the answer already sent stands ("Answer not delivered · Retry", or the tower's
/// refusal with Retry or Dismiss).
private struct NowWaitingCard: View {
    let row: NowWaitingRow
    let isRetrying: Bool
    let onPick: (InlineAskOption) -> Void
    let onRetry: () -> Void
    let onDismiss: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.compact) {
            NowRowLink(row: row)
            // The 44 pt hit areas reach into the card's padding, so the line sits close to the text.
            answerLine
                .padding(.leading, PhoneMetrics.iconColumn + Spacing.cozy)
                .padding(.vertical, -Spacing.compact)
        }
        .card()
    }

    @ViewBuilder private var answerLine: some View {
        switch row.answer {
        case .none:
            EmptyView()
        case let .chips(options):
            // The chips' own hit margins make the gaps: the same between rows as between chips.
            FlowRow(spacing: 0, lineSpacing: 0) {
                ForEach(options) { option in
                    Button { onPick(option) } label: { AnswerChip(text: option.label, isProminent: option.isRecommended) }
                        .buttonStyle(.plain)
                }
            }
            .padding(.horizontal, -AnswerChip.margin)
        case .openForm:
            if case let .ask(id) = row.destination {
                RouteLink(AskRoute(id: id)) { AnswerChip(text: NowAnswer.answerFormTitle, isProminent: false) }
                    .buttonStyle(.plain)
                    .padding(.horizontal, -AnswerChip.margin)
            }
        case .sending, .waitingToSend:
            HStack(spacing: Spacing.compact) {
                if case .sending = row.answer {
                    ProgressView().controlSize(.small)
                }
                Text(row.answer.statusText ?? "").font(TypeScale.meta).foregroundStyle(row.answer.statusTone.color)
            }
            .frame(minHeight: PhoneMetrics.minTouch)
        case .notDelivered, .refused:
            HStack(spacing: Spacing.regular) {
                Text(row.answer.statusText ?? "").font(TypeScale.meta).foregroundStyle(row.answer.statusTone.color)
                Text("·").font(TypeScale.meta).foregroundStyle(.tertiary).accessibilityHidden(true)
                if row.answer.retryRowID != nil {
                    Button(NowAnswer.retryTitle, action: onRetry)
                        .font(.subheadline.weight(.semibold))
                        .foregroundStyle(isRetrying ? PhoneTone.secondary.color : PhoneTone.accent.color)
                        .frame(minHeight: PhoneMetrics.minTouch)
                        .contentShape(Rectangle())
                        .buttonStyle(.plain)
                        .disabled(isRetrying)
                } else {
                    Button(NowAnswer.dismissTitle, action: onDismiss)
                        .font(.subheadline.weight(.semibold))
                        .foregroundStyle(PhoneTone.accent.color)
                        .frame(minHeight: PhoneMetrics.minTouch)
                        .contentShape(Rectangle())
                        .buttonStyle(.plain)
                }
            }
        }
    }
}

/// A quick answer as a chip (mockup 1's `.btn`): a capsule at least 38 pt tall with a 3 pt hit margin all round
/// (a 44 pt tall hit area), so two chips sit 6 pt apart across and down; the recommended one filled with the accent.
private struct AnswerChip: View {
    static let margin = Spacing.compact / 2
    static let capsuleHeight = PhoneMetrics.minTouch - 2 * margin

    let text: String
    let isProminent: Bool

    var body: some View {
        Text(text)
            .font(.subheadline.weight(.semibold))
            .lineLimit(1)
            .foregroundStyle(isProminent ? Color.white : PhoneTone.accent.color)
            .padding(.horizontal, Spacing.medium)
            .frame(minHeight: Self.capsuleHeight)
            .background(isProminent ? PhoneTone.accent.color : Fill.selected, in: Capsule())
            .padding(Self.margin)
            .contentShape(Rectangle())
    }
}

/// The Ended header (#1785): the caps title and its count, then **Clear**, which marks every row shown seen.
private struct NowEndedHeader: View {
    let count: Int
    let onClear: () -> Void

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: 0) {
            SectionHeader(NowModel.endedTitle, count: count, style: .title)
            Button(NowModel.clearTitle, action: onClear)
                .font(.subheadline.weight(.semibold))
                .foregroundStyle(PhoneTone.accent.color)
                .padding(.horizontal, Spacing.small)
                .frame(minHeight: PhoneMetrics.minTouch)
                .contentShape(Rectangle())
                .buttonStyle(.plain)
        }
    }
}

/// One Ended card (#1785): the session's row; a long press (and VoiceOver) offers **Seen**, which takes it off the
/// Inbox on this phone. The header's **Clear** does it for all of them.
private struct NowEndedCard: View {
    let row: NowWaitingRow
    let onSeen: () -> Void

    var body: some View {
        NowRowLink(row: row)
            .card()
            .contextMenu {
                Button(NowModel.seenTitle, systemImage: "eye", action: onSeen)
            }
            .accessibilityAction(named: NowModel.seenTitle, onSeen)
    }
}
