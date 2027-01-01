import ChatUI
import SwiftUI
import WatchtowerKit
import WatchtowerSync

struct SessionRoute: Hashable, Identifiable {
    let id: Int64
}

/// One session, as its chat (spec §5.3, §5.4; mockups 3, 4, 8): the header
/// (workbench, title, one state line that counts while the agent works),
/// the dialog without tools, then the phone's own lines on their way, the
/// permission card and the session's open asks at the foot of the feed,
/// and the composer pinned under it. A Claude session takes a line while
/// it works (PROJ-16 amended); a Codex one takes none from the phone (the
/// bar says to write on the Mac). Opening the
/// screen asks the Mac for the chat (FEED-05) until it goes away. Under the
/// header, a card from the session's record says what to do next once its
/// turn is over (#1784): the summary and Report, Continue, a new session.
/// The actions menu stops, finishes or interrupts the session, opens its
/// report and board target, and closes it (phone session close): a closed
/// session pops back to the workbench, a kept one shows what was kept.
struct WorkchatView: View {
    static let screen = ChatScreen.session

    @Environment(AppEnvironment.self) private var env
    @Environment(\.scenePhase) private var scenePhase
    @Environment(\.columnTab) private var columnTab
    @Environment(\.localPushScope) private var pushScope
    let replica: WorkbenchReplicaModel
    @State private var chat: SessionChatViewModel
    @State private var confirmingStop = false
    /// The close confirmation on screen.
    @State private var closeShown: SessionActionsModel.CloseConfirmation?
    /// The Bash card whose Allow waits for the confirmation.
    @State private var confirmingAllow: PermissionCardModel?
    @State private var sendError: String?
    @State private var showsAgents = false
    @State private var doneDisclosure = WorkchatAgents.DoneDisclosure.automatic
    /// Opens the hand-over sheet; nil while the tower offers no hand-over (an older Mac, or Watchman has the session).
    private let handOver: (() -> Void)?
    /// The session that shows this one's goal; nil for a session without one.
    private let umbrella: WatchmanUmbrella?
    /// The opened hub's store: taken once, so a hub switch never sends this chat's place to another hub's.
    @State private var readingPlaces: ChatReadingPlaceStore?

    init(
        replica: WorkbenchReplicaModel,
        sessionID: Int64,
        store: ReplicaStore,
        requester: SessionChatRequester,
        recordConfirm: @escaping (ActionKind, Int) -> Void,
        readingPlaces: ChatReadingPlaceStore? = nil,
        umbrella: WatchmanUmbrella? = nil,
        handOver: (() -> Void)? = nil
    ) {
        self.replica = replica
        self.umbrella = umbrella
        self.handOver = handOver
        _readingPlaces = State(initialValue: readingPlaces)
        _chat = State(initialValue: Self.chatModel(
            sessionID: sessionID, store: store, requester: requester, recordConfirm: recordConfirm
        ))
    }

    /// The session's main chat: the workchat never shows a subagent's.
    static func chatModel(
        sessionID: Int64,
        store: ReplicaStore,
        requester: SessionChatRequester,
        recordConfirm: @escaping (ActionKind, Int) -> Void
    ) -> SessionChatViewModel {
        SessionChatViewModel(
            sessionID: sessionID, agentID: nil, store: store, requester: requester, recordConfirm: recordConfirm
        )
    }

    private var sessionID: Int64 { chat.sessionID }

    /// The composer's draft, kept by the navigation so a fold that builds this chat again keeps it (iPhone Duo spec §7).
    private var draft: WorkchatDraft { env.navigation.workchatDraft(sessionID) }

    /// This screen as a work alert names it: its own alerts stay quiet while it is on top, since its permission
    /// card asks the same thing. The Watchman chat has no such card and keeps them.
    private var alertScreen: AlertDestination? {
        env.activeHubID.map { .session(hubID: $0, sessionID: sessionID) }
    }

    var body: some View {
        let session = replica.snapshot.session(sessionID)
        let model = session.map { workchat($0, now: .now) }
        Group {
            if let session, let model {
                // Redraws once when a start in flight passes its limit, with no new record. `.now`, not the context's
                // date: before that moment the explicit schedule already reports it.
                TimelineView(.explicit([WorkchatStateCard.flipsAt(session)].compactMap { $0 })) { _ in
                    // Built again only where the schedule can redraw it.
                    content(session, WorkchatStateCard.flipsAt(session) == nil ? model : workchat(session, now: .now))
                }
            } else if let row = SessionActionsModel.closeRows(sessionID: sessionID, snapshot: replica.snapshot, now: .now).last {
                // The tower hid the record mid-close (`outcome_unknown`): its sentence, not "not found".
                CloseWithoutSessionView(row: row, onDismiss: dismissStop)
            } else {
                ContentUnavailableView("Session not found", systemImage: "terminal", description: Text("It was removed on your tower."))
            }
        }
        // A readable column on the Duo's inner display (iPhone Duo spec §6); at ≤ 560 pt nothing changes.
        .frame(maxWidth: PhoneMetrics.readableColumn)
        .frame(maxWidth: .infinity)
        .background(Color(.systemBackground))
        .navigationBarTitleDisplayMode(.inline)
        .safeAreaInset(edge: .bottom, spacing: 0) {
            if let model {
                VStack(spacing: 0) {
                    if let session { liveLine(session) }
                    composer(model.composer)
                }
                .frame(maxWidth: PhoneMetrics.readableColumn)
                .frame(maxWidth: .infinity)
            }
        }
        .toolbar {
            if let badge = model?.agents.badge {
                ToolbarItem(placement: .topBarTrailing) {
                    WorkchatAgentsButton(badge: badge) { showsAgents = true }
                }
            }
            if let session, WorkchatModel.showsShield(menuItems(session, targetID: model?.targetID)) {
                ToolbarItem(placement: .topBarTrailing) {
                    Button { run(.handToWatchman) } label: { WatchmanShieldFace() }
                        .accessibilityLabel(WatchmanPhoneText.handToWatchman)
                }
            }
            ToolbarItem(placement: .topBarTrailing) {
                if let session { menu(session, targetID: model?.targetID) }
            }
        }
        .sheet(isPresented: $showsAgents) {
            if let model {
                WorkchatAgentsSheet(
                    agents: model.agents,
                    disclosure: $doneDisclosure,
                    onOpen: { route in
                        showsAgents = false
                        open(.subagent, route)
                    },
                    onClose: { showsAgents = false }
                )
            }
        }
        .coversChat(while: startingSession)
        .chatCoverScope()
        .confirmationDialog(SessionStartText.stopConfirm, isPresented: $confirmingStop, titleVisibility: .visible) {
            Button("Stop", role: .destructive) { stop() }
            Button("Cancel", role: .cancel) {}
        }
        .sessionCloseFlow(replica: replica, sessionID: sessionID, shown: $closeShown)
        .confirmationDialog(
            confirmingAllow?.allowConfirmTitle ?? "",
            isPresented: Binding(get: { confirmingAllow != nil }, set: { if !$0 { confirmingAllow = nil } }),
            titleVisibility: .visible,
            presenting: confirmingAllow
        ) { card in
            Button(PermissionCardModel.allowLabel) { answer(card, .allow) }
            Button("Cancel", role: .cancel) {}
        } message: { card in
            Text(card.summary).monospaced()
        }
        .alert("Couldn't send", isPresented: Binding(get: { sendError != nil }, set: { if !$0 { sendError = nil } })) {
            Button("OK", role: .cancel) {}
        } message: {
            Text(sendError ?? "")
        }
        .onChange(of: readLines, initial: true) { _, read in
            let rows = read ?? []
            chat.noteOutgoing(rows.compactMap(SessionChatViewModel.Outgoing.init), isRead: read != nil)
            draft.keepSentImages(of: rows.map(\.id) + chat.sentLines.map(\.id))
        }
        // The body's "Session not found"; nil before the replica's first read, which may bring the session.
        .onChange(of: replica.hasRead ? session == nil : nil, initial: true) { _, isMissing in
            chat.noteSession(isMissing: isMissing)
        }
        .onChange(of: scenePhase) { _, phase in
            if phase == .background { chat.enteredBackground() }
        }
        .onChange(of: session?.workbenchID, initial: true) { _, id in
            if let id { draft.attach(env.active?.stagedImages(workbenchID: id)) }
        }
        // `initial`: a kept draft's image line may have settled while this chat was gone (iPhone Duo spec §7).
        .onChange(
            of: DraftProgress(sentID: draft.sentID, lines: lines, deliveries: env.sessionInputs.lineDeliveries), initial: true
        ) { _, now in
            draft.settle(lines: now.lines, deliveries: now.deliveries)
        }
        .onAppear {
            chat.appeared()
            if let alertScreen { env.navigation.screenAppeared(alertScreen) }
        }
        .onDisappear {
            chat.disappeared()
            if let alertScreen { env.navigation.screenDisappeared(alertScreen) }
        }
    }

    // MARK: - Models

    private var grant: DeviceGrant? { replica.snapshot.grant(for: env.linkedDevice?.deviceID) }

    private var permissions: PermissionAccess {
        PermissionAccess(
            replica: replica.snapshot,
            deviceID: env.linkedDevice?.deviceID,
            requested: env.deviceSettings.permissionsRequested,
            inFlight: env.sessionInputs.inFlight,
            sentRequestID: env.sessionInputs.answered[sessionID]
        )
    }

    private func input(_ session: TerminalSessionState, now: Date) -> SessionInputModel {
        SessionInputModel(
            session: session, snapshot: replica.snapshot, grant: grant,
            typingRequested: env.deviceSettings.typingRequested,
            delivered: env.sessionInputs.delivered[session.id], now: now,
            answersPermission: PermissionCardModel.answerable(session, in: replica.snapshot, access: permissions)
        )
    }

    private func workchat(_ session: TerminalSessionState, now: Date) -> WorkchatModel {
        WorkchatModel(
            session: session, chat: chat.chat, snapshot: replica.snapshot, input: input(session, now: now),
            permission: PermissionCardModel.card(for: session, in: replica.snapshot, access: permissions, now: now),
            mac: env.macReachability(now: now), now: now,
            sentRequestID: permissions.sentRequestID, finishDelivery: env.sessionInputs.finishDeliveries[session.id],
            chatIsKept: chat.showsKeptEntries
        )
    }

    private func actions(_ session: TerminalSessionState, now: Date) -> SessionActionsModel {
        SessionActionsModel(
            session: session, snapshot: replica.snapshot, inFlight: env.sessionStarts.inFlight.union(env.sessionInputs.inFlight),
            now: now, showsFinish: input(session, now: now).showsFinish, grant: grant,
            typingRequested: env.deviceSettings.typingRequested, closeResult: env.sessionStarts.closeResults[session.id]
        )
    }

    /// The outbox rows of this session's lines.
    private var lines: [SessionInputModel.LineRow] { readLines ?? [] }

    /// `lines`, or nil while the replica has no session yet: its outbox is not known to be empty then.
    private var readLines: [SessionInputModel.LineRow]? {
        replica.snapshot.session(sessionID).map { input($0, now: .now).lines }
    }

    // MARK: - Layout

    private func content(_ session: TerminalSessionState, _ model: WorkchatModel) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            header(session, model)
            if let umbrella {
                WithWatchmanLine(umbrella: umbrella) { open(.session, SessionRoute(id: umbrella.sessionID)) }
                    .padding(.horizontal, Spacing.large)
                    .padding(.bottom, Spacing.regular)
            }
            if let banner = model.banner {
                MacAwayBannerView(banner: banner)
                    .padding(.horizontal, Spacing.large)
                    .padding(.bottom, Spacing.regular)
            }
            if let card = model.stateCard {
                WorkchatStateCardView(card: card, isSending: env.sessionInputs.inFlight.contains(SessionInputSender.sendKey(sessionID))) {
                    run(card: $0)
                }
                .padding(.horizontal, Spacing.large)
                .padding(.bottom, Spacing.regular)
            }
            feed(session, model)
        }
    }

    private func header(_ session: TerminalSessionState, _ model: WorkchatModel) -> some View {
        VStack(alignment: .leading, spacing: Spacing.compact) {
            if !model.workbenchName.isEmpty {
                Text(model.workbenchName).font(TypeScale.meta).foregroundStyle(.secondary)
            }
            Text(model.title)
                .font(TypeScale.pageTitle)
                .accessibilityAddTraits(.isHeader)
            // Ticks every second; the rest of the screen follows the replica.
            TimelineView(.periodic(from: .now, by: 1)) { context in
                StateLine(model: WorkchatModel.stateLine(session, asOf: env.macReachability(now: context.date).asOf, now: context.date))
            }
        }
        .padding(.horizontal, Spacing.large)
        .padding(.bottom, Spacing.regular)
    }

    private func feed(_ session: TerminalSessionState, _ model: WorkchatModel) -> some View {
        let lines = input(session, now: .now).lines
        let actions = actions(session, now: .now)
        return ChatScreenSight { isInSight in
            bubbles(session, model, lines: lines, actions: actions, isInSight: isInSight)
        }
        // Without entries, the newest own row on screen is the newest bubble.
        .onChange(of: feedShape(model, lines: lines), initial: true) { _, shape in
            chat.feedChanged(entriesEmpty: shape.entriesEmpty, newestLocalRow: shape.newestLocalRow)
        }
    }

    private func bubbles(
        _ session: TerminalSessionState,
        _ model: WorkchatModel,
        lines: [SessionInputModel.LineRow],
        actions: SessionActionsModel,
        isInSight: Bool
    ) -> some View {
        BubbleFeed(
            readingPlace: readingPlaces.map { ChatReadingPlace(key: ChatReadingPlaceKey.session(sessionID), store: $0) },
            isInSight: isInSight,
            reader: draft.readerSignals,
            rows: model.entries.map { BubbleFeedRow(name: $0.id, writtenAt: $0.at) },
            // A cold open's tail: the full chat follows, and the place may be in it.
            isPartial: chat.chat?.partial == true,
            // Its newest line may be growing under the same id.
            isTurnRunning: Self.newestMayGrow(agentWorks: agentWorks(session), chat: chat.chat),
            onPlaceReached: { chat.placeReached() },
            onRestoring: { chat.restoring($0) },
            items: {
                ForEach(model.inlineAsks.reversed()) { ask in
                    inlineAsk(ask, model).bottomUpItem(name: "ask-\(ask.id)", isBelowRows: true)
                }
                if let card = model.permission {
                    permissionCard(card).bottomUpItem(isBelowRows: true)
                }
                if let notice = model.finishNotice {
                    ChatBubble(role: .watchtower, text: notice).bottomUpItem(isBelowRows: true)
                }
                if let notice = model.answerNotice {
                    ChatBubble(role: .watchtower, text: notice).bottomUpItem(isBelowRows: true)
                }
                ForEach(model.answerRows.reversed()) { AnswerRowView(row: $0, onDismiss: dismissLine).bottomUpItem(isBelowRows: true) }
                if let kept = actions.keptNotice {
                    KeptNoticeView(notice: kept) { env.sessionStarts.dismissKept(sessionID: sessionID) }.bottomUpItem(isBelowRows: true)
                }
                ForEach((actions.stopRows + actions.interruptRows + actions.closeRows).reversed()) {
                    StopRowView(row: $0, onDismiss: dismissStop).bottomUpItem(isBelowRows: true)
                }
                ForEach(lines.reversed()) { row in
                    PendingLineView(row: row, images: draft.sentImages[row.id] ?? [], onCancel: cancelLine, onDismiss: dismissLine)
                        .onAppear { chat.localRowAppeared(.pending(row.id)) }
                        .onDisappear { chat.localRowDisappeared(.pending(row.id)) }
                        .bottomUpItem(name: "pending-\(row.id)", isBelowRows: true)
                }
                ForEach(chat.sentLines.reversed()) { line in
                    VStack(alignment: .trailing, spacing: Spacing.small) {
                        SentImagesRow(images: draft.sentImages[line.id] ?? [])
                        // Re-read once when the heartbeat expires, so "Agent took it" steps back to "Sent" on time;
                        // a new heartbeat redraws the view and moves the date. No tick.
                        TimelineView(.explicit(env.macAwayAt(now: .now).map { [$0] } ?? [])) { _ in
                            ChatBubble(role: .owner, text: line.text, caption: lineCaption(line.id, session))
                        }
                    }
                    .onAppear { chat.localRowAppeared(.sent(line.id)) }
                    .onDisappear { chat.localRowDisappeared(.sent(line.id)) }
                    .bottomUpItem(name: "sent-\(line.id)", isBelowRows: true)
                }
                dialog(model, hasOwnLines: !lines.isEmpty)
                if let earlier = chat.earlierText {
                    ChatBubble(role: .watchtower, text: earlier).bottomUpItem()
                }
            }
        )
    }

    private func feedShape(_ model: WorkchatModel, lines: [SessionInputModel.LineRow]) -> FeedShape {
        FeedShape(
            entriesEmpty: model.entries.isEmpty,
            newestLocalRow: lines.last.map { .pending($0.id) } ?? chat.sentLines.last.map { .sent($0.id) }
        )
    }

    /// The chat's entries, or why there are none yet; newest first, like the feed.
    @ViewBuilder
    private func dialog(_ model: WorkchatModel, hasOwnLines: Bool) -> some View {
        // The phone's kept copy until the tower's fresh one replaces it in place.
        if let keptAt = chat.keptAt {
            KeptChatCaption(keptAt: keptAt, waitingTooLong: chat.waitingTooLong).bottomUpItem()
        }
        WorkchatEntryRow.feedItems(model.entries) { chat.newestBubbleAppeared() }
        if chat.chat == nil {
            Group {
                if chat.waitingForKeys {
                    Text("Unlock this iPhone to see the chat.")
                } else if chat.waitingTooLong {
                    Text(SessionChatText.tooLong)
                } else {
                    Label(SessionChatText.asking, systemImage: "ellipsis.bubble")
                }
            }
            .font(TypeScale.meta)
            .foregroundStyle(.secondary)
            .multilineTextAlignment(.center)
            .frame(maxWidth: .infinity)
            .padding(.vertical, Spacing.large)
            .bottomUpItem()
        } else if model.entries.isEmpty, !hasOwnLines, chat.sentLines.isEmpty {
            ChatBubble(role: .watchtower, text: "No messages yet")
                .onAppear { chat.newestBubbleAppeared() }
                .bottomUpItem()
        }
    }

    @ViewBuilder
    private func permissionCard(_ card: PermissionCardModel) -> some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            InlinePermissionCard(
                toolName: card.tool,
                summary: card.summary,
                allowBlockedNote: card.allowBlock?.note,
                isAnswering: !card.canAnswer,
                showsButtons: card.showsButtons,
                onAllow: {
                    if card.confirmsAllow {
                        confirmingAllow = card
                    } else {
                        answer(card, .allow)
                    }
                },
                onDeny: { answer(card, .deny) }
            )
            if let hint = card.hint {
                Text(hint.text).font(TypeScale.meta).foregroundStyle(.secondary).textSelection(.enabled)
                if hint == .turnOn {
                    Button("Turn On") { Task { await env.deviceSettings.setPermissionsRequested(true) } }
                        .buttonStyle(SecondaryActionStyle())
                }
                if let error = env.deviceSettings.permissionsError {
                    Text(error).font(TypeScale.meta).foregroundStyle(PhoneTone.red.color)
                }
            }
        }
    }

    @ViewBuilder
    private func inlineAsk(_ card: WaitingCardModel, _ model: WorkchatModel) -> some View {
        if case let .ask(askID) = card.destination {
            InlineAskCard(
                askID: askID,
                kind: card.kindLabel.lowercased(),
                title: card.title,
                options: model.askOptions[askID] ?? [],
                isAnswering: env.askAnswerer.isSending(askID) || isAnswerPending(askID),
                failure: answerFailure(askID),
                onPick: { pick(askID, $0) },
                onOpen: { open(.ask, AskRoute(id: askID)) }
            )
        }
    }

    /// "Agent took it" once the agent works on a submitted line, else where the Mac put it (#2936). Never while
    /// the Mac is away or the chat is the kept copy: the Working state may be old.
    private func lineCaption(_ id: String, _ session: TerminalSessionState) -> String? {
        guard let delivery = env.sessionInputs.lineDeliveries[id] else { return nil }
        let stale = !env.macReachability(now: .now).isOnline || chat.keptAt != nil
        return WorkchatLineProgress.caption(
            delivery: delivery, deliveredAt: env.sessionInputs.lineDeliveredAt[id], session: session, stale: stale
        ) ?? delivery.caption(for: session)
    }

    /// Whether the chat's newest entry may still be written, for its reading place, which keeps no end over it
    /// (#3459): the agent works, the chat's own read says a turn runs while the hook state lags, or a live chat's
    /// cold-open tail came, whose activity comes with the full chat, so nobody knows yet. A whole chat with no activity
    /// (a failed read, an older Mac) has the hook state alone.
    static func newestMayGrow(agentWorks: Bool, chat: SessionChat?) -> Bool {
        guard !agentWorks else { return true }
        guard let chat, chat.live else { return false }
        return chat.activity.map { $0.turnActive || $0.current != nil } ?? chat.partial
    }

    /// The main agent is in its turn, not only background work or child sessions.
    private func agentWorks(_ session: TerminalSessionState) -> Bool {
        WorkchatLiveLineModel.shows(
            live: session.live, stateKind: session.stateKind, stateGlyph: session.stateGlyph, activity: chat.chat?.activity,
            fromKeptCopy: chat.keptAt != nil
        )
    }

    /// The agent's live line at the foot of the screen, over the composer or its hint (#2936): while a live session
    /// works, with or without a composer (a Codex session gets the line too), and not for background work alone
    /// (`WorkchatLiveLineModel.agentWorks`), so the second's tick runs only then.
    /// A kept copy (FEED-06) or an away Mac makes it stale.
    @ViewBuilder
    private func liveLine(_ session: TerminalSessionState) -> some View {
        if agentWorks(session) {
            TimelineView(.periodic(from: .now, by: 1)) { context in
                let mac = env.macReachability(now: context.date)
                if let line = WorkchatLiveLineModel.make(
                    stateKind: session.stateKind, stateGlyph: session.stateGlyph, stateAt: session.stateAt,
                    activity: chat.chat?.activity, macOnline: mac.isOnline, fromKeptCopy: chat.keptAt != nil, dataAt: chat.keptAt ?? mac.asOf
                ) {
                    WorkchatLiveLineRow(model: line, now: context.date)
                }
            }
        }
    }

    @ViewBuilder
    private func composer(_ state: ComposerState) -> some View {
        if case let .hidden(hint) = state {
            if let hint {
                TypingHintBar(hint: hint, error: env.deviceSettings.typingError) {
                    Task { await env.deviceSettings.setTypingRequested(true) }
                }
            }
        } else if let bar = state.bar {
            @Bindable var draft = draft
            WorkchatComposerBar(
                text: $draft.typedText,
                mode: bar.mode,
                isSending: env.sessionInputs.inFlight.contains(SessionInputSender.sendKey(sessionID)) || draft.isWaiting,
                note: bar.note,
                images: draft.images,
                loadingPhotos: $draft.loadingPhotos
            ) { send() }
        }
    }

    private func menuItems(_ session: TerminalSessionState, targetID: Int64?) -> [WorkchatMenuItem] {
        WorkchatModel.menu(actions: actions(session, now: .now), targetID: targetID, handsOver: handOver != nil)
    }

    private func menu(_ session: TerminalSessionState, targetID: Int64?) -> some View {
        Menu {
            ForEach(menuItems(session, targetID: targetID), id: \.self) { item in
                if item.startsSection { Divider() }
                Button(item.title, systemImage: item.systemImage, role: item.isDestructive ? .destructive : nil) { run(item) }
            }
        } label: {
            Image(systemName: "ellipsis.circle").frame(minWidth: PhoneMetrics.minTouch, minHeight: PhoneMetrics.minTouch)
        }
        .accessibilityLabel("Session actions")
    }

    // MARK: - Pushes and the start-session sheet

    /// The tab this chat is on, for its sheet and its pushes.
    private var sheetTab: AppTab { columnTab ?? env.navigation.tab }

    private func push(_ push: WorkchatPushes.Push) -> LocalPushKey {
        push.key(sessionID: sessionID, tab: sheetTab, scope: pushScope)
    }

    private func open(_ push: WorkchatPushes.Push, _ value: some Hashable) {
        env.navigation.setLocalPush(value, for: self.push(push))
    }

    /// New session from the state card, on the tab's host (`TabSheet`): the started session opens over this chat.
    private func startSession() {
        guard let session = replica.snapshot.session(sessionID) else { return }
        let target = session.targetID.flatMap { id in replica.snapshot.targets.first { $0.id == id } }
        let request = StartSessionRequest(
            workbenchID: session.workbenchID, target: target, fixed: target != nil, opens: .localPush(push(.session)))
        env.navigation.present(.startSession(request), in: sheetTab, scope: pushScope)
    }

    private var startingSession: Bool {
        if case .startSession = env.navigation.sheet[sheetTab] { true } else { false }
    }

    // MARK: - Actions

    private func run(_ item: WorkchatMenuItem) {
        switch item {
        case .stop: confirmingStop = true
        case .finish: perform { try await env.sessionInputs.finish(sessionID: sessionID) }
        case .interrupt: perform { try await env.sessionInputs.interrupt(sessionID: sessionID) }
        case .report: open(.report, true)
        case let .openTarget(id): open(.target, BoardTargetRoute(id: id))
        case .handToWatchman: handOver?()
        case .close: closeShown = replica.snapshot.session(sessionID).map { actions($0, now: .now).closeConfirmation }
        }
    }

    private func run(card action: WorkchatStateCard.Action) {
        switch action {
        case .report: open(.report, true)
        case .newSession: startSession()
        case .continueSession:
            perform { try await env.sessionInputs.send(sessionID: sessionID, text: WorkchatStateCard.continueLine) }
        }
    }

    private func send() {
        perform { try await draft.send(sessionID: sessionID, through: env.sessionInputs) }
    }

    /// A one-tap answer: the pick goes into the ask's draft and is sent as
    /// the full form would send it.
    private func pick(_ askID: Int64, _ option: InlineAskOption) {
        guard let ask = replica.snapshot.asks.first(where: { $0.id == askID }), let quick = ask.quick else { return }
        env.askDrafts.update(askID) { $0.picks[quick.questionID] = AskQuestionPick(labels: [option.label]) }
        perform { try await env.askAnswerer.send(ask) }
    }

    /// An answer to the ask still waits in the outbox.
    private func isAnswerPending(_ askID: Int64) -> Bool {
        replica.snapshot.pending.contains {
            $0.action.kind == .askAnswer && $0.entityRecordName == AskAnswerer.recordName(askID) && $0.state == .pending
        }
    }

    /// Why the ask's last answer did not land, worded as on Now; the form closes on Send, so the card says it.
    private func answerFailure(_ askID: Int64) -> String? {
        guard let ask = replica.snapshot.asks.first(where: { $0.id == askID }) else { return nil }
        return NowAnswer.of(
            ask, pending: replica.snapshot.pending, flushStopped: false, macOnline: true, writing: false,
            overlay: replica.snapshot.answerOverlay(askID)
        ).failureText
    }

    /// Allow once (after the Bash confirmation) or Deny.
    private func answer(_ card: PermissionCardModel, _ behavior: PermissionAnswerParams.Behavior) {
        perform { try await env.sessionInputs.answer(sessionID: card.sessionID, requestID: card.requestID, behavior: behavior) }
    }

    private func stop() {
        perform { try await env.sessionStarts.stop(sessionID: sessionID) }
    }

    private func cancelLine(_ row: PendingAction) {
        perform { try await env.sessionInputs.cancel(row) }
    }

    private func dismissLine(_ row: PendingAction) {
        do {
            try env.sessionInputs.dismiss(row)
        } catch {
            sendError = BoardWriteText.sendError(error)
        }
    }

    private func dismissStop(_ row: PendingAction) {
        do {
            try env.sessionStarts.dismiss(row)
        } catch {
            sendError = BoardWriteText.sendError(error)
        }
    }

    /// Runs one outbox write; its failure is the alert.
    private func perform(_ write: @escaping () async throws -> some Any) {
        Task {
            do {
                _ = try await write()
            } catch {
                sendError = BoardWriteText.sendError(error)
            }
        }
    }
}

/// One entry of the session's chat in the workchat's bubbles (mockup 3):
/// the owner's lines and ask answers right, the agent's text left, the
/// brief and Watchtower's lines as captions, subagents are in the agents sheet.
struct WorkchatEntryRow: View {
    let entry: SessionChat.Entry
    @State private var briefOpen = false

    /// The entries as items of a `BubbleFeed`, newest first.
    static func feedItems(_ entries: [SessionChat.Entry], newestAppeared: @escaping () -> Void) -> some View {
        ForEach(entries.reversed()) { entry in
            Self(entry: entry)
                .onAppear { if entry.id == entries.last?.id { newestAppeared() } }
                .bottomUpItem(name: entry.id)
        }
    }

    var body: some View {
        switch entry.kind {
        case .owner:
            ChatBubble(role: .owner, text: entry.text)
        case .askAnswer:
            ChatBubble(role: .owner, text: entry.text, caption: Self.askCaption(entry.askID))
        case .watchtower:
            ChatBubble(role: .watchtower, text: entry.text)
        case .agent:
            ChatBubble(role: .agent, text: entry.text)
        case .brief:
            brief
        case .separator:
            ChatBubble(role: .watchtower, text: "New conversation")
        default:
            EmptyView()
        }
    }

    private var brief: some View {
        VStack(spacing: Spacing.small) {
            Button {
                briefOpen.toggle()
            } label: {
                Label(Self.briefLabel(entry.title), systemImage: briefOpen ? "chevron.down" : "chevron.right")
                    .labelStyle(.titleAndIcon)
                    .font(TypeScale.meta)
                    .foregroundStyle(.secondary)
                    .frame(maxWidth: .infinity, minHeight: PhoneMetrics.minTouch)
                    .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .accessibilityHint(briefOpen ? "Hides the brief" : "Shows the brief the session got")
            if briefOpen {
                ChatMarkdown(text: entry.text)
                    .font(.footnote)
                    .foregroundStyle(.secondary)
                    .frame(maxWidth: .infinity, alignment: .leading)
            }
        }
    }

    static func askCaption(_ askID: Int64?) -> String {
        askID.map { "Ask #\($0) · via Watchtower" } ?? "Ask · via Watchtower"
    }

    static func briefLabel(_ title: String?) -> String {
        guard let title, !title.isEmpty else { return "Brief" }
        return "Brief · \(title)"
    }

}

/// What to do next with a session whose turn is over (#1784): a plain card
/// with the title, the finish summary clipped to four lines (the report has
/// it whole), the details, and up to two actions, the first one primary
/// unless it is Report.
private struct WorkchatStateCardView: View {
    static let summaryLines = 4

    let card: WorkchatStateCard
    let isSending: Bool
    let onAction: (WorkchatStateCard.Action) -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            Text(card.title).font(.footnote.weight(.semibold))
            if let summary = card.summary {
                Text(summary).font(.subheadline).lineLimit(Self.summaryLines)
            }
            ForEach(card.details, id: \.self) { detail in
                Text(detail).font(TypeScale.meta).foregroundStyle(.secondary)
            }
            if !card.actions.isEmpty {
                ViewThatFits(in: .horizontal) {
                    HStack(spacing: Spacing.regular) { buttons }
                    VStack(spacing: Spacing.regular) { buttons }
                }
            }
        }
        .card()
    }

    @ViewBuilder
    private var buttons: some View {
        ForEach(Array(card.actions.enumerated()), id: \.element) { index, action in
            let button = Button(action.title) { onAction(action) }
                .disabled(action == .continueSession && isSending)
                .accessibilityHint(action.accessibilityHint)
            if index == 0, action != .report {
                button.buttonStyle(ProminentActionStyle())
            } else {
                button.buttonStyle(SecondaryActionStyle())
            }
        }
    }
}

/// The Mac away (mockup 8): a moon, "**Your Mac is asleep** · last seen
/// 12 min ago. New lines go when it wakes." on a gray tint.
private struct MacAwayBannerView: View {
    let banner: MacAwayBanner

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
            Image(systemName: "moon.fill").foregroundStyle(.secondary).accessibilityHidden(true)
            Text(banner.title).fontWeight(.semibold) + Text(banner.detail)
        }
        .font(.footnote)
        .padding(.vertical, Spacing.cozy)
        .padding(.horizontal, Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(
            PhoneTone.gray.color.opacity(ChipTint.fillOpacity),
            in: RoundedRectangle(cornerRadius: Radius.container, style: .continuous)
        )
        .accessibilityElement(children: .combine)
    }
}

/// A line the phone sent that the Mac has not applied: its bubble dimmed,
/// how far it got (or why it is held, with Cancel), or the Mac's refusal
/// with Dismiss.
private struct PendingLineView: View {
    let row: SessionInputModel.LineRow
    let images: [StagedImage]
    let onCancel: (PendingAction) -> Void
    let onDismiss: (PendingAction) -> Void

    var body: some View {
        VStack(alignment: .trailing, spacing: Spacing.small) {
            SentImagesRow(images: images).opacity(PhoneOpacity.pending)
            switch row.state {
            case let .waiting(caption):
                ChatBubble(role: .owner, text: row.text, caption: caption, isPending: true)
            case let .held(caption):
                ChatBubble(role: .owner, text: row.text, caption: caption, isPending: true)
                button("Cancel", label: "Cancel the queued message") { onCancel(row.pending) }
            case let .failed(message):
                ChatBubble(role: .owner, text: row.text, isPending: true)
                Text(message).font(.caption2).foregroundStyle(PhoneTone.red.color)
                button("Dismiss", label: "Dismiss the message") { onDismiss(row.pending) }
            }
        }
        .frame(maxWidth: .infinity, alignment: .trailing)
    }

    private func button(_ title: String, label: String, action: @escaping () -> Void) -> some View {
        Button(action: action) {
            Text(title).frame(minHeight: PhoneMetrics.minTouch).contentShape(Rectangle())
        }
        .font(TypeScale.meta)
        .buttonStyle(.borderless)
        .accessibilityLabel(label)
    }
}

/// The phone's Stop (or Interrupt) until the Mac applies it, or the Mac's
/// refusal with Dismiss.
struct StopRowView: View {
    let row: SessionActionsModel.StopRow
    let onDismiss: (PendingAction) -> Void

    var body: some View {
        switch row.state {
        case .sending:
            ChatBubble(role: .watchtower, text: row.line ?? row.title)
        case let .failed(message):
            FailedNotice(message: message, label: "Dismiss the failed \(row.title.lowercased())") { onDismiss(row.pending) }
        }
    }
}

/// One answer the phone sent to a prompt: how far it got, or the Mac's
/// refusal (e.g. "Answered on your tower") with Dismiss.
private struct AnswerRowView: View {
    let row: PermissionAnswerRow
    let onDismiss: (PendingAction) -> Void

    var body: some View {
        switch row.state {
        case let .waiting(caption):
            ChatBubble(role: .watchtower, text: caption)
        case let .failed(message):
            FailedNotice(message: message, label: "Dismiss the answer") { onDismiss(row.pending) }
        }
    }
}

/// A refusal from the Mac at the foot of the feed, with Dismiss.
private struct FailedNotice: View {
    let message: String
    let label: String
    let onDismiss: () -> Void

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
            Text(message).font(TypeScale.meta).foregroundStyle(PhoneTone.red.color)
            Spacer(minLength: Spacing.regular)
            Button(action: onDismiss) {
                Text("Dismiss").frame(minHeight: PhoneMetrics.minTouch).contentShape(Rectangle())
            }
            .font(TypeScale.meta)
            .buttonStyle(.borderless)
            .accessibilityLabel(label)
        }
    }
}

/// The card of a close the tower answered `kept` (mockup screen 5): what it kept and why, what to do, and Dismiss
/// at the bottom right, on the waiting-for-you tint with its 1 pt border.
struct KeptNoticeView: View {
    let notice: SessionActionsModel.KeptNotice
    let onDismiss: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            Text(notice.title).font(TypeScale.rowEmphasis)
            ForEach(notice.lines) { line in
                Group {
                    if let kind = line.kind {
                        Text("• \(kind) \(Text(line.name).italic()): \(line.reason)")
                    } else {
                        Text("• \(Text(line.name).italic()): \(line.reason)")
                    }
                }
                .font(TypeScale.meta)
                .accessibilityLabel(line.text)
            }
            Text(notice.body).font(TypeScale.meta).foregroundStyle(.secondary)
            HStack {
                Spacer(minLength: 0)
                Button(action: onDismiss) {
                    Text("Dismiss").frame(minHeight: PhoneMetrics.minTouch).contentShape(Rectangle())
                }
                .font(TypeScale.meta)
                .buttonStyle(.borderless)
                .accessibilityLabel("Dismiss the kept close")
            }
        }
        .padding(Spacing.regular)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(
            PhoneTone.waitingForYou.color.opacity(ChipTint.fillOpacity),
            in: RoundedRectangle(cornerRadius: Radius.container, style: .continuous)
        )
        .overlay(
            RoundedRectangle(cornerRadius: Radius.container, style: .continuous)
                .strokeBorder(PhoneTone.waitingForYou.color.opacity(ChipTint.strokeOpacity), lineWidth: 1)
        )
    }
}

/// A session the tower hid while closing it (`outcome_unknown`), or whose close is still on its way: the close's
/// line or the tower's sentence, with Dismiss on a refusal.
private struct CloseWithoutSessionView: View {
    let row: SessionActionsModel.StopRow
    let onDismiss: (PendingAction) -> Void

    var body: some View {
        switch row.state {
        case .sending:
            ContentUnavailableView(row.line ?? row.title, systemImage: "terminal")
        case let .failed(message):
            ContentUnavailableView {
                Label(SessionStartText.closeNotConfirmed, systemImage: "terminal")
            } description: {
                Text(message)
            } actions: {
                Button("Dismiss") { onDismiss(row.pending) }
                    .accessibilityLabel("Dismiss the failed close")
            }
        }
    }
}

/// Why the composer is missing (board #515), with Turn On when the phone's
/// own toggle is off — the same request as Settings' "Type into sessions".
private struct TypingHintBar: View {
    let hint: SessionInputModel.TypingHint
    let error: String?
    let onTurnOn: () -> Void

    var body: some View {
        BottomActionBar {
            VStack(alignment: .leading, spacing: Spacing.compact) {
                HStack(spacing: Spacing.regular) {
                    Label(hint.text, systemImage: "keyboard")
                        .font(.footnote)
                        .foregroundStyle(.secondary)
                        .textSelection(.enabled)
                        .frame(maxWidth: .infinity, alignment: .leading)
                    if hint == .turnOn {
                        Button("Turn On", action: onTurnOn)
                            .buttonStyle(.bordered)
                            .frame(minHeight: PhoneMetrics.minTouch)
                    }
                }
                if let error {
                    Text(error).font(.caption).foregroundStyle(PhoneTone.red.color)
                }
            }
        }
    }
}

/// What the first-frame measurement needs to know of the feed.
private struct FeedShape: Equatable {
    let entriesEmpty: Bool
    let newestLocalRow: SessionChatViewModel.LocalRow?
}

/// What can settle the draft's image line: it went out, or its row or delivery changed.
private struct DraftProgress: Equatable {
    let sentID: String?
    let lines: [SessionInputModel.LineRow]
    let deliveries: [String: SessionInputDelivery]
}

// MARK: - The screens a workchat pushes

/// What a session's workchat pushes over itself: its Report, its target, an ask, a subagent's chat and another session.
/// On the session's screen (`SessionScreenContent`), not on the workchat: when the session becomes its goal's umbrella
/// the overview takes the workchat's place, and what is open over it stays.
/// The navigation keeps the pushes (`localPush`), so a fold that builds the screen again pushes them again (iPhone Duo
/// spec §7, A3).
struct WorkchatPushes: ViewModifier {
    enum Push: String, CaseIterable {
        case report, target, ask, subagent, session

        func key(sessionID: Int64, tab: AppTab, scope: String) -> LocalPushKey {
            LocalPushKey(tab: tab, slot: "workchat-\(sessionID)-\(rawValue)", scope: scope)
        }
    }

    @Environment(AppEnvironment.self) private var env
    @Environment(\.columnTab) private var columnTab
    @Environment(\.localPushScope) private var pushScope
    let replica: WorkbenchReplicaModel
    let sessionID: Int64

    private func push(_ push: Push) -> LocalPushKey {
        push.key(sessionID: sessionID, tab: columnTab ?? env.navigation.tab, scope: pushScope)
    }

    func body(content: Content) -> some View {
        content
            // An alert tap shows its screen, not one this chat pushed over it.
            .dismissesOwnPushes { [navigation = env.navigation, pushes = Push.allCases.map(push)] in
                for key in pushes { navigation.clearLocalPush(key) }
            }
            // `item:` for the Report too, though it has no value: with `isPresented:` SwiftUI laid the pushed screen out
            // again and again inside one commit, which held the main thread for seconds to minutes (hosted tests, #4134).
            .navigationDestination(item: env.navigation.localPush(push(.report), as: Bool.self)) { _ in
                SessionReportView(replica: replica, sessionID: sessionID, store: env.store, requester: env.reportRequests)
                    .detailRoot(isFirst: false)
                    .environment(\.localPushScope, push(.report).slot)
            }
            .navigationDestination(item: env.navigation.localPush(push(.target), as: BoardTargetRoute.self)) { route in
                BoardTargetDetailView(replica: replica, writer: env.boardWriter, targetID: route.id)
                    .detailRoot(isFirst: false)
                    .environment(\.localPushScope, push(.target).slot)
            }
            .navigationDestination(item: env.navigation.localPush(push(.ask), as: AskRoute.self)) { route in
                // Back is the way to this session: the form hides its Open session (#1786).
                AskView(replica: replica, drafts: env.askDrafts, answerer: env.askAnswerer, askID: route.id, openedFromSessionID: sessionID)
                    .accessibilityIdentifier(ScreenID.ask)
                    .detailRoot(isFirst: false)
                    .environment(\.localPushScope, push(.ask).slot)
            }
            .navigationDestination(item: env.navigation.localPush(push(.subagent), as: SessionChatRoute.self)) { route in
                SessionChatView(
                    replica: replica, route: route, store: env.store, requester: env.chatRequests,
                    recordConfirm: env.recordConfirm
                )
                .detailRoot(isFirst: false)
                .environment(\.localPushScope, push(.subagent).slot)
            }
            .navigationDestination(item: env.navigation.localPush(push(.session), as: SessionRoute.self)) { route in
                SessionScreen(replica: replica, sessionID: route.id, store: env.store, requester: env.chatRequests)
                    .detailRoot(isFirst: false)
                    .environment(\.localPushScope, push(.session).slot)
            }
    }
}
