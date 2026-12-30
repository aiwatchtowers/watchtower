import SwiftUI
import WatchtowerDesign
import WatchtowerInterface
import WatchtowerKit

/// A card's screen (mockups §2, §4, §5): the header line, the blocks through `PhoneArtifactView` with each button's
/// state and each ref row's native actions, or the text when there are no blocks (with the newer-version banner
/// when the blocks do not read here); Dismiss and Done at the bottom of an artifact, which mark only the drawn
/// version; the ⋯ menu with Run Now; the brief's few lines over its full text (`InboxShortBriefView`) and its History. Opening an unread card marks it read, by its hash too. A past
/// brief day opens from its record (`InboxCenter.card`).
struct InboxCardDetailView: View {
    let center: InboxCenter
    let cardID: String
    let inputs: InboxInputs
    var shot: InboxShot?
    /// What the screen says once its card is gone (`goneLine`); nil leaves the screen.
    var gone: String?
    @Environment(\.openURL) private var openURL
    @Environment(\.dismiss) private var dismiss
    @Environment(AppEnvironment.self) private var env
    @Environment(\.columnTab) private var columnTab
    @State private var showsMenu = false
    @State private var markedRead = false
    /// Run Now's start form (#2683), open while the owner fills it.
    /// Run Now on a form this build cannot read.
    @State private var runNotice: String?

    var body: some View {
        if let card = center.card(cardID), !center.hidden.isHidden(card: card) {
            let model = InboxCardModel(
                card: card, platform: .phone, grants: inputs.grants, blocksReadable: InboxCardDocument.readable(card), now: inputs.now,
                hidden: center.hidden
            )
            screen(model)
                .onAppear {
                    showsMenu = shot?.showsCardMenu ?? false
                    markRead(model)
                }
        } else if let gone {
            Text(gone)
                .font(TypeScale.rowTitle)
                .foregroundStyle(.secondary)
                .frame(maxWidth: .infinity, maxHeight: .infinity)
        } else {
            Color.clear.onAppear { dismiss() }
        }
    }

    private static let historyAnchor = "history"

    /// Opening an unread card the tower marks read sends `read` once (its drawn hash): an artifact, today's brief
    /// or a past brief day (spec "Brief history"), as the list's Mark as Read swipe does.
    static func marksReadOnOpen(_ card: InboxCard) -> Bool {
        card.unread && InboxSwipeActions.marksRead(card)
    }

    /// A past brief day whose record the hub deleted meanwhile has nothing for this day (spec failure table); back
    /// returns to the brief. Any other gone card leaves its screen.
    static func goneLine(_ route: InboxRoute) -> String? {
        if case .briefDay = route { return InboxPhoneText.nothingForThisDay }
        return nil
    }

    private func screen(_ model: InboxCardModel) -> some View {
        let header = InboxCardHeader(model, now: inputs.now)
        return ScrollViewReader { proxy in
            ScrollView {
                scrollContent(model, header: header)
            }
            .onAppear {
                if shot?.scrollsToHistory == true { proxy.scrollTo(Self.historyAnchor, anchor: .top) }
            }
        }
        .pushedTitle(header.showsTitle ? model.title : "")
        .toolbar {
            if model.card.automation != nil {
                ToolbarItem(placement: .topBarTrailing) {
                    Button { showsMenu.toggle() } label: { Image(systemName: "ellipsis.circle") }
                        .accessibilityLabel(InboxPhoneText.more)
                }
            }
        }
        .overlay(alignment: .topTrailing) {
            if showsMenu {
                ZStack(alignment: .topTrailing) {
                    // A tap anywhere else closes it.
                    Color.clear.contentShape(Rectangle()).onTapGesture { showsMenu = false }
                    menu(model)
                }
            }
        }
        .safeAreaInset(edge: .bottom, spacing: 0) {
            if Self.showsArtifactBar(model.card, header: header) {
                bar(model)
            }
        }
    }

    /// The tab this card is on: its Reply and start form open on that tab's host (`TabSheet`), so a fold keeps them.
    private var sheetTab: AppTab { columnTab ?? env.navigation.tab }

    private func reply(_ row: InboxRefRowModel, on model: InboxCardModel) {
        env.navigation.present(.reply(ReplyRequest(center: center, cardID: model.id, row: row)), in: sheetTab)
    }

    private func scrollContent(_ model: InboxCardModel, header: InboxCardHeader) -> some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            // A decision card carries its own context line, a short brief its title and day.
            if model.card.legacy?.short != nil {
                InboxShortBriefHeader(card: model.card)
            } else if !InboxCardRowModel.isDecision(model.card) {
                Text(header.line).font(TypeScale.meta).foregroundStyle(.secondary).padding(.horizontal, Spacing.large)
            }
            if let refusal = runNotice ?? Self.refusal(center.rowState(model.id), barShown: Self.showsArtifactBar(model.card, header: header)) {
                Text(refusal).font(TypeScale.meta).foregroundStyle(.red).padding(.horizontal, Spacing.large)
            }
            if Self.showsUnconfirmedBanner(model.card, center.rowState(model.id)) {
                InboxUnconfirmedCard(center: center, card: model).padding(.horizontal, Spacing.small)
            }
            if let short = model.card.legacy?.short {
                InboxShortBriefView(center: center, cardID: model.id, short: short, inputs: inputs) { content(model) }
            } else {
                content(model)
            }
            if model.card.legacy?.kind == .morningBrief {
                InboxBriefHistorySection(history: InboxBriefHistory(card: model.card, recorded: Set(center.briefDays.keys), host: inputs.host))
                    .id(Self.historyAnchor)
            }
        }
        .padding(.top, Spacing.compact)
        .padding(.bottom, Spacing.large)
        .opacity(showsMenu ? PhoneOpacity.disabled : 1)
    }

    /// The tower's refusal of the card's own press (Run Now with its form, Done, Dismiss), in red under the header,
    /// as the list's row shows it. Not delivered is the Retry bar's when the card draws that bar, never shown twice;
    /// a card without the bar (pinned Waiting for me) keeps the line, or the reason would be gone.
    static func refusal(_ state: InboxRowState?, barShown: Bool) -> String? {
        guard case let .refused(sentence, retry)? = state else { return nil }
        if case .outbox = retry, barShown { return nil }
        return sentence
    }

    /// "Run … now · Didn't confirm" over a card whose own press (Run now) the hub could not confirm. Never over a
    /// decision card: its press state lives on the proposal it names, and its card shows Didn't confirm with Refresh.
    static func showsUnconfirmedBanner(_ card: InboxCard, _ state: InboxRowState?) -> Bool {
        InboxListView.showsUnconfirmed(card, state)
    }

    /// Dismiss and Done under an artifact: they close the drawn version (`closeOutput`). Waiting for me lists rows
    /// that are done one by one (mockup §2), and a recipe's artifact carrying a proposal is decided by its decision
    /// card, never closed: neither has the bar.
    static func showsArtifactBar(_ card: InboxCard, header: InboxCardHeader) -> Bool {
        artifactBar(card, showsTitle: header.showsTitle)
    }

    /// The card has Done: its screen draws the artifact bar (the list's Done swipe, `InboxSwipeActions`). A card the
    /// feed built ahead of its automation's write (`Card.unwritten`) has none until that write.
    static func hasDone(_ card: InboxCard) -> Bool {
        artifactBar(card, showsTitle: InboxCardHeader.showsTitle(card))
    }

    private static func artifactBar(_ card: InboxCard, showsTitle: Bool) -> Bool {
        card.cardKind == .artifact && !showsTitle && card.unwritten != true && !InboxCardRowModel.isDecision(card)
    }

    @ViewBuilder
    private func content(_ model: InboxCardModel) -> some View {
        if InboxCardRowModel.isDecision(model.card) {
            // An approval or a reminder opened from the list (mockup final.html §5 "Card"): its decision card, with
            // Approve and Reject (or Done and Snooze) as Needs approval draws them.
            InboxApprovalCard(center: center, card: model, inputs: inputs).padding(.horizontal, Spacing.small)
        } else if let banner = model.unsupportedBanner {
            Text(banner)
                .font(TypeScale.meta)
                .card()
                .padding(.horizontal, Spacing.small)
            text(model)
        } else if let document = document(model) {
            let own = ownButtons(model, document: document)
            PhoneArtifactView(document: document, cardActionCount: own.count, onRef: { open($0, model) }, onAction: { press($0, model, document) })
                .environment(\.phoneArtifactInputs, inputs(model))
            if model.card.legacy?.kind == .tracks {
                InboxFootnote(text: InboxText.trackHint)
            }
            if !own.isEmpty {
                // The card's own buttons press first but draw under its blocks, as the Mac's card does.
                PhoneArtifactButtons(buttons: own) { press($0, model, document) }
                    .environment(\.phoneArtifactInputs, inputs(model))
                    .padding(.horizontal, Spacing.large)
            }
        } else {
            text(model)
        }
    }

    private func text(_ model: InboxCardModel) -> some View {
        PhoneArtifactText(markdown: model.card.body.isEmpty ? model.preview : model.card.body)
    }

    private func document(_ model: InboxCardModel) -> ArtifactDocument? {
        if case let .document(document) = InboxCardDocument.decode(model.card) { return document }
        return nil
    }

    /// The card's own buttons (before its blocks' in press order).
    private func ownButtons(_ model: InboxCardModel, document: ArtifactDocument) -> [PhoneArtifactButton] {
        let blockCount = document.blocks.reduce(0) { $0 + $1.actions.count }
        let ownCount = max(0, model.actions.count - blockCount)
        return model.actions.filter { $0.index < ownCount }.map {
            PhoneArtifactButton(
                label: $0.label, kind: ArtifactActionKind(rawValue: $0.kind == "link" ? "open" : $0.kind) ?? .open, primary: false, index: $0.index
            )
        }
    }

    // MARK: - Presses

    private func markRead(_ model: InboxCardModel) {
        guard !markedRead, Self.marksReadOnOpen(model.card), shot == nil else { return }
        markedRead = true
        Task {
            await center.press { model.request(.read, requestID: $0) }
        }
    }

    private func cardVerb(_ verb: ActVerb, _ model: InboxCardModel) {
        Task { await center.press { model.request(verb, requestID: $0) } }
    }

    /// Run Now (D7): a recipe with a start form opens the sheet first; one without sends as before.
    private func runNow(_ model: InboxCardModel) {
        runNotice = nil
        switch InboxRunNow.route(model, inputs: inputs) {
        case let .form(fields):
            let form = StartFormSheetModel(name: model.card.automation?.name ?? model.title, fields: fields)
            env.navigation.present(.startForm(form, .inboxCard(model, center: center, host: inputs.host)), in: sheetTab)
        case .unreadable: runNotice = StartFormText.unreadable
        case .notAllowed: runNotice = InboxRunNow.notAllowed(inputs)
        case .send, .confirm: cardVerb(.runNow, model)
        }
    }

    private func press(_ index: Int, _ model: InboxCardModel, _ document: ArtifactDocument) {
        guard let action = model.actions.first(where: { $0.index == index }), action.enabled else { return }
        if case let .refused(_, retry)? = center.rowState(InboxPress.buttonRow(model.id, index)), case .outbox = retry {
            // Not delivered: the button is its own named Retry.
            Task { await center.retry(retry) }
            return
        }
        if action.kind == "link" {
            let flattened = document.flattenedActions(cardActions: [])
            let offset = index - (model.actions.count - flattened.count)
            if flattened.indices.contains(offset), case let .open(text) = flattened[offset].payload, let url = PhoneArtifactLayout.webURL(text) {
                openURL(url)
            } else if let url = PhoneArtifactLayout.webURL(model.card.link) {
                openURL(url)
            }
            return
        }
        Task {
            await center.press { model.press(action, requestID: $0) }
        }
    }

    static func buttonRow(_ cardID: String, _ index: Int) -> String {
        InboxPress.buttonRow(cardID, index)
    }

    private func isBusy(_ model: InboxCardModel) -> Bool {
        if case .busy? = center.rowState(model.id) { return true }
        return false
    }

    private func open(_ ref: ArtifactRef, _ model: InboxCardModel) {
        guard let row = model.refRows.first(where: { $0.facts.kind.rawValue == ref.kind.rawValue && $0.facts.id == ref.id }) else { return }
        env.navigation.inboxPath.append(InboxRoute.row(cardID: model.id, row: row.key))
    }

    // MARK: - Parts

    @ViewBuilder
    private func bar(_ model: InboxCardModel) -> some View {
        if let state = center.rowState(model.id), case let .refused(_, retry) = state, state.isUndelivered {
            // Not delivered: the card's one action is its named Retry ("Retry Done"), the same action again.
            PrimaryActionBar(
                primary: BarAction(title: state.retryTitle) { Task { await center.retry(retry) } }, capsOnWideScreen: true
            )
        } else {
            decisionBar(model)
        }
    }

    private func decisionBar(_ model: InboxCardModel) -> some View {
        PrimaryActionBar(
            primary: BarAction(title: InboxText.done, isEnabled: !isBusy(model)) {
                cardVerb(.done, model)
            },
            secondary: BarAction(title: InboxText.dismiss, isEnabled: !isBusy(model)) {
                cardVerb(.dismiss, model)
            },
            capsOnWideScreen: true
        )
    }

    private func menu(_ model: InboxCardModel) -> some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            if model.card.automation != nil {
                Button(InboxText.runNow) {
                    showsMenu = false
                    runNow(model)
                }
                .font(TypeScale.rowTitle)
                .disabled(center.rowState(model.id) == .unknown || isBusy(model) || center.rowState(model.id)?.isUndelivered == true)
            }
            Text(InboxText.macOnlyMenuNote).font(TypeScale.meta).foregroundStyle(.secondary)
        }
        .frame(maxWidth: 240, alignment: .leading)
        .padding(Card.padding)
        .background(.regularMaterial, in: RoundedRectangle(cornerRadius: Card.radius, style: .continuous))
        .shadow(radius: 12)
        .padding(.trailing, Spacing.large)
        .padding(.top, Spacing.compact)
    }
}

/// Each button's state for the renderer (mockup §4): the card model's rules — a Mac-only kind or a missing grant
/// disabled as "Chat — on your Mac" —, then the press on its way, refused, or unconfirmed.
enum InboxCardButtons {
    @MainActor
    static func state(_ index: Int, _ model: InboxCardModel, center: InboxCenter) -> PhoneArtifactButtonState {
        guard let action = model.actions.first(where: { $0.index == index }) else { return PhoneArtifactButtonState() }
        var state = PhoneArtifactButtonState(enabled: action.enabled)
        if !action.enabled, action.note == InboxText.onYourMac {
            state.label = InboxPhoneText.macOnlyLabel(action.label, note: action.note)
        } else {
            state.note = action.note
        }
        let row = center.rowState(InboxPress.buttonRow(model.id, index))
        switch row {
        case .busy?: state.busyLabel = action.label
        case let .refused(sentence, .outbox)?:
            // Not delivered: the button retries the same press, and says so.
            state.label = InboxPhoneText.retryTitle(label: action.label)
            state.note = sentence
        case let .refused(sentence, _)?: state.note = sentence
        case .unknown?:
            // Never sent again: Refresh, drawn with the note, forgets this button's press alone.
            state.note = InboxText.didntConfirmPhone
            state.recoveryTitle = InboxText.refresh
        case nil: break
        }
        return state
    }

    /// The renderer's inputs for a card screen: each button's state, its recovery (Refresh after Didn't confirm,
    /// `refreshRows`), and the ref rows' actions.
    @MainActor
    static func inputs(_ model: InboxCardModel, center: InboxCenter, refRow: @escaping (ArtifactRef) -> PhoneRefRowActions) -> PhoneArtifactInputs {
        var inputs = PhoneArtifactInputs(refRow: refRow)
        inputs.buttonState = { state($0, model, center: center) }
        inputs.onRecover = { index in Task { await center.refresh(rows: refreshRows(index, model)) } }
        return inputs
    }

    /// The rows a button's Refresh forgets: that button's press alone (`InboxPress.buttonRow`).
    static func refreshRows(_ index: Int, _ model: InboxCardModel) -> [String] {
        [InboxPress.buttonRow(model.id, index)]
    }
}

extension InboxCardDetailView {
    /// The renderer's inputs for `model`.
    func inputs(_ model: InboxCardModel) -> PhoneArtifactInputs {
        let actions = InboxRefRowActions(
            center: center, card: model, now: inputs.now, revealed: { shot?.revealed[$0] },
            onReply: { reply($0, on: model) }, openURL: { openURL($0) }
        )
        return InboxCardButtons.inputs(model, center: center) { actions($0) }
    }
}

/// A card screen's header (mockup §4): "ϟ Weekly mail roundup · run #12 · 2 h ago", "ϟ Release checklist · Updated
/// 12 min ago", else the card's source line. Waiting for me and the Track my threads and Idea finder entries take
/// their title as the screen's title (mockup §2, §5).
struct InboxCardHeader: Equatable {
    let line: String
    let showsTitle: Bool

    init(_ model: InboxCardModel, now: Date) {
        let card = model.card
        let at = InboxCardRowModel.date(card.stamp)
        showsTitle = Self.showsTitle(card)
        if showsTitle {
            line = InboxCardRowModel(model, now: now).meta
        } else if let automation = card.automation, let at {
            line = InboxPhoneText.cardHeader(automation: automation.name, run: automation.runID, at: at, living: card.living, now: now)
        } else {
            line = model.sourceLine
        }
    }

    /// Waiting for me (pinned, with rows waiting), Track my threads and Idea finder take their title as the screen's.
    static func showsTitle(_ card: InboxCard) -> Bool {
        (card.pinned && card.refFacts.contains { $0.open && $0.waits }) || card.legacy?.kind == .tracks || card.legacy?.kind == .ideas
    }
}

/// Run Now from a card (D7, #2683): `run_now` with the start form's values when the sheet was filled, as before
/// without one.
enum InboxRunNow {
    /// Where Run Now goes: the form only with the start-sessions grant (the tower refuses values without it).
    static func route(_ model: InboxCardModel, inputs: InboxInputs) -> StartFormRoute {
        StartFormRoute(card: model.card, startSessionsAllowed: inputs.startSessions)
    }

    /// Why Run Now's form does not open: the grant could not be read, or the tower did not allow this phone.
    static func notAllowed(_ inputs: InboxInputs) -> String {
        inputs.grantProblem ?? AutomationRunText.notAllowed(inputs.host)
    }

    @MainActor
    static func send(_ model: InboxCardModel, form: StartFormSheetModel?, center: InboxCenter) async {
        let input = form?.rawInput
        await center.press { model.request(.runNow, requestID: $0, input: input) }
    }
}
