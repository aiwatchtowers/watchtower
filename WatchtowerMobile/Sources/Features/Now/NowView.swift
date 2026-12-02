import SwiftUI
import WatchtowerKit

/// A screen pushed on Now's stack: Settings, from the gear (design pass
/// spec §5); the Not delivered list, from its row (relay client mockup 5a); Settings → Macs, from a refused Mac's term
/// row (relay client Phase 5, S61).
enum NowRoute: Hashable, CaseIterable {
    case settings
    case notDelivered
    case macs
}

/// The Now tab (spec §5.5, mockup 1): the Mac status chip, Waiting for you
/// across every workbench (each row a card, a quick question with its
/// one-tap answers), Working with timers, then the next meeting with
/// Record. A `ScrollView`, so each row is its own link.
struct NowView: View {
    /// What sits at the top of the list, in order: how old the data is right under the chip (#1873), the Relay
    /// banner above Waiting to send (Phase 1's row stays where it is).
    enum TopBlock: Hashable {
        case chip, freshness, relayBanner, outbox, backgroundAI
    }

    static let topBlocks: [TopBlock] = [.chip, .freshness, .relayBanner, .outbox, .backgroundAI]

    @Environment(AppEnvironment.self) private var env
    @Environment(LinkingViewModel.self) private var linking
    @State private var answerError: String?
    @State private var showsSubscription = false
    /// A banner to show in place of the live one (the screenshot tour's frames); its actions do nothing.
    private let bannerOverride: RelayBannerModel?
    /// Term rows to show in place of the live ones (the screenshot tour's frames).
    private let termRowsOverride: [NowTermRow]?
    /// How far the screen's clock runs ahead of the real one (the screenshot tour's next-meeting frame).
    private let clockOffset: TimeInterval
    /// Retries of an ask's undelivered answer under way, by its outbox row.
    @State private var retrying: Set<String> = []

    init(banner: RelayBannerModel? = nil, termRows: [NowTermRow]? = nil, clockOffset: TimeInterval = 0) {
        bannerOverride = banner
        termRowsOverride = termRows
        self.clockOffset = clockOffset
    }

    private var replica: WorkbenchReplicaModel { env.workbenchReplica }

    /// The hub on screen, named as its Relay banner names it.
    private var macName: String {
        NowHubName.of(links: linking.links, hubID: env.activeSession.hubID, hubName: env.activeSession.hubName)
    }

    var body: some View {
        @Bindable var navigation = env.navigation
        return NavigationStack(path: $navigation.nowPath) {
            // The working timers tick, and the Mac turns asleep by the clock
            // alone.
            TimelineView(.periodic(from: .now, by: 1)) { context in
                let date = context.date.addingTimeInterval(clockOffset)
                content(
                    NowModel(
                        snapshot: replica.snapshot, linked: env.linkedDevice != nil, now: date,
                        backlog: env.activeSession.outboxBacklog, macName: macName,
                        seenEnded: env.endedSeen.seen(hubID: env.activeSession.hubID),
                        // The badge's own source: the tab's count and the rows agree.
                        typing: replica.typing,
                        answering: env.askAnswerer.isSending
                    ),
                    date: date
                )
            }
            .navigationTitle("Now")
            .toolbar {
                ToolbarItem(placement: .topBarTrailing) {
                    NavigationLink(value: NowRoute.settings) {
                        Image(systemName: "gearshape")
                    }
                    .accessibilityLabel("Settings")
                }
            }
            .hubSwitcher()
            .navigationDestination(for: NowRoute.self) { route in
                switch route {
                case .settings: SettingsView()
                case .notDelivered: NotDeliveredView()
                case .macs: MacsView()
                }
            }
            .navigationDestination(for: MacDetailRoute.self) { MacDetailView(hubID: $0.hubID) }
            .navigationDestination(for: String.self) { EventDetailView(eventID: $0) }
            // An event detail pushed here opens its recap here (Open recap).
            .navigationDestination(for: CalendarRoute.self) { route in
                switch route {
                case let .event(id): EventDetailView(eventID: id)
                case .recordings: RecordingsListView()
                case let .recap(id): RecapView(transcriptID: id)
                }
            }
            .navigationDestination(for: AskRoute.self) { route in
                AskView(replica: replica, drafts: env.askDrafts, answerer: env.askAnswerer, askID: route.id)
            }
            // A permission request's row opens its session (#517).
            .navigationDestination(for: SessionRoute.self) { route in
                WorkchatView(replica: replica, sessionID: route.id, store: env.store, requester: env.chatRequests)
            }
            .navigationDestination(for: SessionChatRoute.self) { route in
                SessionChatView(replica: replica, route: route, store: env.store, requester: env.chatRequests)
            }
            .navigationDestination(for: BoardTargetRoute.self) { route in
                BoardTargetDetailView(replica: replica, writer: env.boardWriter, targetID: route.id)
            }
            .refreshable { await env.refresh(.pull) }
            .sheet(isPresented: $showsSubscription) {
                RelaySubscriptionSheet { showsSubscription = false }
            }
        }
    }

    private func content(_ model: NowModel, date: Date) -> some View {
        ScrollView {
            LazyVStack(alignment: .leading, spacing: 0) {
                ForEach(Self.topBlocks, id: \.self) { block in
                    switch block {
                    case .chip:
                        HubSwitcherChip(now: date)
                    case .freshness:
                        // The Relay banner below says when Relay does not answer.
                        ReplicaFreshnessLine(now: date, showsOffline: false)
                    case .relayBanner:
                        NowRelayBanner(override: bannerOverride, termRowsOverride: termRowsOverride) { showsSubscription = true }
                    case .outbox:
                        if let outbox = model.outbox {
                            NowOutboxGroup(rows: outbox)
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
                    }
                }
                SectionHeader("Waiting for you", count: model.waitingCount, tone: model.waitingHeaderTone)
                waiting(model)
                if !model.working.isEmpty {
                    SectionHeader("Working", count: model.working.count)
                    working(model)
                }
                if !model.ended.isEmpty {
                    NowEndedHeader(count: model.ended.count) {
                        env.endedSeen.markSeen(model.endedKeys, hubID: env.activeSession.hubID, now: date)
                    }
                    VStack(spacing: Spacing.regular) {
                        ForEach(model.ended) { row in
                            NowEndedCard(row: row) { markSeen(row, now: date) }
                        }
                    }
                }
                if let next = NextMeetingCardModel(events: env.calendarReplica.snapshot.events, now: date, calendar: .current) {
                    SectionHeader("Next meeting")
                    NextMeetingRow(card: next)
                }
            }
            .padding(.horizontal, Spacing.large)
            .padding(.bottom, Spacing.large)
        }
        .background(Color(.systemBackground))
        .alert("Couldn't send", isPresented: Binding(get: { answerError != nil }, set: { if !$0 { answerError = nil } })) {
            Button("OK", role: .cancel) {}
        } message: {
            Text(answerError ?? "")
        }
    }

    /// One card per row, then "N more on your Mac".
    @ViewBuilder
    private func waiting(_ model: NowModel) -> some View {
        if let empty = model.emptyText {
            Text(empty)
                .font(TypeScale.rowTitle)
                .foregroundStyle(.secondary)
                .padding(.horizontal, Spacing.small)
        } else {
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
    }

    /// One card of flat rows split by hairlines.
    private func working(_ model: NowModel) -> some View {
        VStack(spacing: 0) {
            ForEach(Array(model.working.enumerated()), id: \.element.id) { index, row in
                if index > 0 {
                    CardRowDivider()
                }
                NavigationLink(value: SessionRoute(id: row.id)) {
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
            }
        }
        .card(padding: EdgeInsets(top: Spacing.small, leading: Spacing.medium, bottom: Spacing.small, trailing: Spacing.medium))
    }

    // MARK: - Quick answers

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
              let row = replica.snapshot.pending.first(where: { $0.id == rowID }) else { return }
        do {
            try env.askAnswerer.dismiss(row)
        } catch {
            answerError = error.localizedDescription
        }
    }

    /// **Seen** on an ended row: it leaves Now on this phone until the session ends again.
    private func markSeen(_ row: NowWaitingRow, now: Date) {
        guard let key = row.endedKey else { return }
        env.endedSeen.markSeen(key, hubID: env.activeSession.hubID, now: now)
    }

    /// A one-tap answer: the pick goes into the ask's draft and is sent as
    /// the full form would send it (the workchat's path).
    private func pick(_ row: NowWaitingRow, _ option: InlineAskOption) {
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
        guard override == nil else { return [] }
        return NowTermRow.rows(
            links: linking.links, activeHubID: env.activeSession.hubID, activeBanner: banner,
            hold: env.relayAccount?.termHold ?? .none, now: now)
    }

    private func model(now: Date) -> RelayBannerModel? {
        if let override { return override }
        let session = env.activeSession
        let center = env.relayAccount
        let link = linking.links.first { $0.hubID == session.hubID }?.link
        return RelayBannerModel.banner(
            availability: env.relay.availability, phase: center?.phase ?? .checking,
            unconfirmedPurchase: center?.unconfirmed != nil, updateRequired: center?.updateRequired ?? false,
            wasPaying: center?.wasPaying ?? false, route: session.route, relayOnly: relayOnly(link, session),
            hubOnRelayAt: link?.hubOnRelayAt, unansweredSince: session.relayUnansweredSince, request: link?.transportRequest,
            pressRefusal: refused[session.hubID], lastUpdate: session.heartbeat?.updatedAt,
            macName: NowHubName.of(links: linking.links, hubID: session.hubID, hubName: session.hubName), now: now,
            link: link, termHold: center?.termHold ?? .none
        )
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
            action, session: session, center: env.relayAccount, open: openSubscription, forget: { forgetting = session.hubID }
        ) else { return }
        isPressing = true
        refused[session.hubID] = nil
        Task {
            refused[session.hubID] = await work.value
            isPressing = false
        }
    }
}

/// A refused Mac's quiet row on Now (S61): its name and the term's line in the secondary tone, opening Settings → Macs.
/// No button of its own, no divider.
private struct NowTermRowView: View {
    let row: NowTermRow

    var body: some View {
        NavigationLink(value: row.destination) {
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
            SectionHeader(rows.waitingTitle, count: count)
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
            NavigationLink(value: NowRoute.notDelivered) {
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
        case let .ask(id): NavigationLink(value: AskRoute(id: id), label: label)
        case let .session(id): NavigationLink(value: SessionRoute(id: id), label: label)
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
                NavigationLink(value: AskRoute(id: id)) { AnswerChip(text: NowAnswer.answerFormTitle, isProminent: false) }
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
            .frame(minHeight: PhoneMetrics.minTouch)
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
            SectionHeader(NowModel.endedTitle, count: count)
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

/// One Ended card (#1785): the session's row; a long press (and VoiceOver) offers **Seen**, which takes it off Now
/// on this phone. The header's **Clear** does it for all of them.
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

/// The next meeting as a calendar row (mockup 1), tap for the event, with
/// Record under it only within ten minutes of its start (#1785).
private struct NextMeetingRow: View {
    @Environment(AppEnvironment.self) private var env
    let card: NextMeetingCardModel

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            NavigationLink(value: card.id) {
                CalendarRow(model: card.row)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            if card.showsRecord {
                RecordButton {
                    Task { await env.recorder.recordMeeting(card.meetingEvent) }
                }
                .disabled(!env.canStartCapture)
            }
        }
    }
}
