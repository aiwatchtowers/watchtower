import AppKit
import WatchtowerChatText
import SwiftUI
import WatchtowerCore
import ChatUI

/// Where the drawer host puts its content and its drawer. Expanding never
/// resizes the content: it keeps the width it had beside the drawer and the
/// drawer covers it, so a terminal's pty never gets a near-zero column
/// count (the split view detaches a hidden terminal for the same reason).
enum OwnerAskDrawerLayout {
    /// The content never gets narrower than this beside the drawer.
    static let minContentWidth: CGFloat = 200
    /// The drawer never gets narrower than its own minimum: a pane with no
    /// room for both shows it covering, as expanded.
    static let minDrawerWidth = CGFloat(OwnerAsksViewModel.drawerWidthRange.lowerBound)

    struct Frames: Equatable {
        /// The content's width, covered or not.
        let content: CGFloat
        /// The drawer's leading edge and width.
        let drawerX: CGFloat
        let drawer: CGFloat
        /// The drawer covers the content (expanded, or no room beside it):
        /// the content is hidden and its terminal takes no focus.
        let covers: Bool
    }

    /// Whether a pane `total` wide has room for the drawer beside its
    /// content; without it the drawer covers the content.
    static func fitsBeside(total: CGFloat) -> Bool {
        total - minContentWidth >= minDrawerWidth
    }

    static func frames(total: CGFloat, drawerWidth: CGFloat, hasDrawer: Bool, expanded: Bool) -> Frames {
        guard hasDrawer else { return Frames(content: total, drawerX: total, drawer: 0, covers: false) }
        let room = total - minContentWidth
        guard fitsBeside(total: total) else { return Frames(content: total, drawerX: 0, drawer: total, covers: true) }
        let drawer = min(max(drawerWidth, minDrawerWidth), room)
        let content = total - drawer
        return expanded
            ? Frames(content: content, drawerX: 0, drawer: total, covers: true)
            : Frames(content: content, drawerX: content, drawer: drawer, covers: false)
    }

    /// Whether the content is covered, for `askDrawerCovers`: by this
    /// host's drawer, or by an outer host's (a session pane's host inside
    /// the page-level one) — an inner host never uncovers what an outer one
    /// covers.
    static func contentCovered(outer: Bool, by frames: Frames) -> Bool {
        outer || frames.covers
    }
}

/// The drawer's body under its header (spec 2026-11-24 "The chat view"):
/// the question view, and over it the "Not clear?" chat while it is shown.
/// The question is hidden under the chat, never removed: its scroll
/// position and the answer bar's state survive.
enum OwnerAskDrawerExplainLayers {
    enum Layer { case question, chat }

    static func layers(explaining: Bool) -> [(layer: Layer, visible: Bool)] {
        explaining ? [(.question, false), (.chat, true)] : [(.question, true)]
    }
}

/// Lays an ask drawer beside `workspace` (spec 2026-10-03 Part 8): a
/// session's terminal, or the whole workspace for an ask filed outside the
/// app. The drawer is resizable from its leading edge (its width kept by
/// `OwnerAsksViewModel.drawerWidth`) and can take the whole width, drawn
/// over the workspace (`OwnerAskDrawerLayout`).
struct OwnerAskDrawerHost<Workspace: View>: View {
    let vm: WorkbenchesViewModel
    /// The ask to show here; nil leaves `workspace` alone.
    let ask: OwnerAsk?
    /// The closed list to show here in place of an ask (#1713).
    var closedList: OwnerAsksViewModel.ClosedListKey?
    /// The agent browser of the session here (#3215): while its panel is open the
    /// drawer has the tabs Browser | Asks.
    var browser: BrowserPanelModel?
    /// The split draws the drawer over its other pane (`WorkspaceAreaView`):
    /// here is only the content, in the same place of the tree.
    var standsAside = false
    @ViewBuilder let workspace: () -> Workspace
    @State private var liveWidth: Double?

    init(
        vm: WorkbenchesViewModel,
        ask: OwnerAsk?,
        closedList: OwnerAsksViewModel.ClosedListKey? = nil,
        browser: BrowserPanelModel? = nil,
        standsAside: Bool = false,
        @ViewBuilder workspace: @escaping () -> Workspace
    ) {
        self.vm = vm
        self.ask = ask
        self.closedList = closedList
        self.browser = browser
        self.standsAside = standsAside
        self.workspace = workspace
    }
    @Environment(\.askDrawerCovers) private var outerCovers

    private var hasAsk: Bool { ask != nil || closedList != nil }
    private var openBrowser: BrowserPanelModel? { browser?.isOpen == true ? browser : nil }

    var body: some View {
        let asks = vm.asks
        let hasDrawer = !standsAside && (hasAsk || openBrowser != nil)
        GeometryReader { geometry in
            let frames = OwnerAskDrawerLayout.frames(
                total: geometry.size.width, drawerWidth: CGFloat(liveWidth ?? asks.drawerWidth),
                hasDrawer: hasDrawer, expanded: OwnerAskDrawerExpansion(asks: asks, browser: browser, hasAsk: hasAsk).isExpanded
            )
            let expanded = frames.covers
            ZStack(alignment: .topLeading) {
                // Hidden, never removed or resized, under an expanded drawer:
                // the terminal host, the board and Monaco keep their identity,
                // state and size.
                workspace()
                    .frame(width: frames.content, height: geometry.size.height)
                    .opacity(expanded ? 0 : 1)
                    .disabled(expanded)
                    .allowsHitTesting(!expanded)
                    .accessibilityHidden(expanded)
                    .environment(\.askDrawerCovers, OwnerAskDrawerLayout.contentCovered(outer: outerCovers, by: frames))
                if hasDrawer {
                    HStack(spacing: 0) {
                        if !expanded { Divider() }
                        OwnerAskDrawerContent(vm: vm, ask: ask, closedList: closedList, browser: openBrowser)
                    }
                    .frame(width: frames.drawer, height: geometry.size.height)
                    .overlay(alignment: .leading) {
                        if !expanded {
                            PanelResizeHandle(
                                width: Binding(get: { asks.drawerWidth }, set: { asks.setDrawerWidth($0) }),
                                liveWidth: $liveWidth,
                                range: OwnerAsksViewModel.drawerWidthRange,
                                growsLeftward: true
                            )
                        }
                    }
                    .offset(x: frames.drawerX)
                }
            }
        }
        // What is in front stays there when an ask comes; the browser comes forward when
        // the last one closes. An ask the owner opened himself is shown by `openAskDrawer`.
        .onChange(of: ask?.id) { _, id in browser?.asksChanged(hasAsk: id != nil || closedList != nil) }
        .onChange(of: closedList) { _, list in browser?.asksChanged(hasAsk: list != nil || ask != nil) }
    }
}

/// What a drawer shows, beside its host or in the other pane's place: the
/// ask, else the closed list, in the tabs Browser | Asks while the session's
/// browser is open.
struct OwnerAskDrawerContent: View {
    let vm: WorkbenchesViewModel
    let ask: OwnerAsk?
    let closedList: OwnerAsksViewModel.ClosedListKey?
    /// An open panel only.
    let browser: BrowserPanelModel?

    var body: some View {
        if let browser {
            BrowserDrawerTabs(vm: vm, browser: browser, hasAsk: ask != nil || closedList != nil) { asksPane }
        } else {
            asksPane
        }
    }

    @ViewBuilder private var asksPane: some View {
        if let ask {
            OwnerAskDrawer(vm: vm, ask: ask)
        } else if let closedList {
            OwnerAskClosedListPane(vm: vm, key: closedList)
        }
    }
}

/// One ask, next to the terminal of the session that filed it: a header
/// (kind, title, target, age, "k of N ›", expand, close), a scroll body —
/// the notice of the last answer, the agent's header card, the question
/// card, then the review document or the checklist, and a note — and the
/// answer bar. A closed ask (answered, withdrawn) shows the same read-only:
/// its answer, or the draft kept when the agent withdrew it under the owner.
/// With no field focused and the drawer active — clicked, or opened from
/// the keyboard — its bare keys work (`OwnerAskDrawerKeys`, board #412):
/// the keyboard cursor outlines the question, step or note it is on.
struct OwnerAskDrawer: View {
    let vm: WorkbenchesViewModel
    let ask: OwnerAsk
    /// Its embedded chats run a spec review's Discuss threads, so a reply
    /// outlives the drawer; nil (a host without the app state): no threads.
    @Environment(AppState.self) private var appState: AppState?
    @Environment(\.askDrawerExpansion) private var sharedExpansion
    @Environment(\.askDrawerInSplit) private var isInSplit
    @State private var scrollTarget: DocumentScrollTarget?
    @State private var showingDiff = false
    @State private var topHeight: CGFloat = 0
    /// The question layer's height: caps the spec review's questions panel.
    @State private var layerHeight: CGFloat = 0
    @State private var cursor: Int?
    @State private var fieldFocus: OwnerAskFieldFocus?
    @State private var commentStep: OwnerAskCommentStep?
    /// The open review ask's spec review (spec 2026-10-25 §7); nil for
    /// other asks, a closed one, or without the CLI.
    @State private var specReview: SpecReviewModel?
    /// **Read the spec** was pressed, or the drawer opened before the
    /// reviewer's row existed: the classic view stays put, a finished
    /// review only offers a banner.
    @State private var showClassic = false
    /// The ask whose spec review has had its first load: until then an
    /// open review ask shows nothing, so the classic view never flashes
    /// before the screen replaces it.
    @State private var specReviewLoadedFor: Int64?

    private var asks: OwnerAsksViewModel { vm.asks }

    /// An open review ask of a spec or a plan, with the CLI: it may have a spec review.
    private var specReviewApplies: Bool {
        SpecReviewPresentation.applies(kind: ask.kind, docType: ask.docType, isOpen: ask.isOpen, hasCLI: vm.cli != nil)
    }

    private var specReviewMode: SpecReviewPresentation.DrawerMode {
        guard specReviewApplies else { return .classic(nil) }
        let loaded = specReviewLoadedFor == ask.id
        return SpecReviewPresentation.drawerMode(row: loaded ? specReview?.row : nil, showClassic: showClassic, loaded: loaded)
    }

    /// The spec review screen is up (or about to be): its own Send and
    /// Approve answer the ask, so the footer's verdict buttons and the keys
    /// that write the classic draft stand aside.
    /// The loaded model when it is the shown ask's: on a switch to the
    /// next ask it is the previous one's until `loadSpecReview` runs, and
    /// its panel, verdicts and ⌘↩ must not act for the new ask.
    private var shownSpecReview: SpecReviewModel? { specReview?.ask.id == ask.id ? specReview : nil }

    private var showsSpecReview: Bool { specReviewMode == .review || specReviewMode == .loading }

    /// Input goes to the draft only while the ask is open and no answer is
    /// being written (`OwnerAsksViewModel.editDraft`).
    private var editable: Bool { ask.isOpen && !asks.isAnswering(ask.id) }

    private var keys: OwnerAskDrawerKeys {
        OwnerAskDrawerKeys(
            vm: vm, ask: ask, editable: editable, cursor: $cursor, fieldFocus: $fieldFocus, commentStep: $commentStep,
            draftKeys: !showsSpecReview
        )
    }

    var body: some View {
        let keys = keys
        ScrollViewReader { proxy in
            content
                .background(OwnerAskKeyCatcher(
                    onPress: { [asks, ask] press in
                        if press.key == .escape {
                            // Esc outside the chat's composer: back to the question.
                            if asks.isExplaining(ask.id) { return escapeFromExplain(press) }
                            // Esc in an ask opened from a closed list: back to it (#1713).
                            return asks.escapeInDrawer(projectID: ask.projectID, otherModifiers: press.otherModifiers,
                                                       isRepeat: press.isRepeat)
                        }
                        return keys.press(press)
                    },
                    onMouseDown: { [asks, projectID = ask.projectID] inside in asks.setDrawerKeysActive(inside, projectID: projectID) },
                    resizeEdge: isInSplit || (sharedExpansion?.isExpanded ?? asks.drawerExpanded) ? 0 : PanelResizeHandle.thickness,
                    // Back to a closed list keeps the keyboard in the drawer (#1713).
                    canHandBack: { [vm, projectID = ask.projectID] in vm.drawerHandsBackKeyboard(projectID: projectID) },
                    loan: asks.keyboardLoan(projectID: ask.projectID),
                    onKey: keys.answerKey(pressAnswerKey)
                ))
                .onChange(of: cursor) { _, _ in
                    if let stop = keys.shownStop { withAnimation { proxy.scrollTo(stop) } }
                }
        }
        .modifier(OwnerAskLinks(vm: vm, projectID: ask.projectID, sessionID: ask.sessionID))
        .sheet(isPresented: $showingDiff) { OwnerAskDiffSheet(asks: asks, ask: ask) }
        .task(id: ask.id) { await loadSpecReview() }
        .onDisappear { specReview?.stopPolling() }
        // "k of N ›" swaps the ask under the same drawer.
        .onChange(of: ask.id) { _, _ in
            scrollTarget = nil
            showingDiff = false
            cursor = nil
            fieldFocus = nil
            commentStep = nil
        }
    }

    /// The key catcher's Esc while the chat is shown: it reaches the catcher
    /// only when the composer does not have the keyboard, so the draft does
    /// not matter.
    private func escapeFromExplain(_ press: OwnerAskKeyMap.Press) -> Bool {
        guard asks.drawerKeysActive.contains(ask.projectID), !press.otherModifiers, !press.isRepeat,
              AskExplainPresentation.escapeLeavesChat(composerFocused: false, draft: "")
        else { return false }
        closeExplain()
        return true
    }

    private var content: some View {
        VStack(spacing: 0) {
            if let origin = asks.closedListOrigins[ask.projectID] {
                OwnerAskClosedBackRow(vm: vm, key: origin)
            }
            OwnerAskDrawerHeader(vm: vm, ask: ask)
            Divider()
            // The question stays in the tree under the chat, hidden: its
            // scroll and the answer bar's state survive (spec 2026-11-24).
            ZStack {
                ForEach(OwnerAskDrawerExplainLayers.layers(explaining: asks.isExplaining(ask.id)), id: \.layer) { entry in
                    layer(entry.layer)
                        .opacity(entry.visible ? 1 : 0)
                        .disabled(!entry.visible)
                        .allowsHitTesting(entry.visible)
                        .accessibilityHidden(!entry.visible)
                }
            }
        }
        .background(Color(nsColor: .textBackgroundColor))
    }

    @ViewBuilder
    private func layer(_ layer: OwnerAskDrawerExplainLayers.Layer) -> some View {
        switch layer {
        case .question: questionLayer
        case .chat:
            if let item = asks.explainItem(ask.id) {
                AskExplainPane(asks: asks, ask: ask, item: item, onBack: closeExplain)
            }
        }
    }

    /// The ask's body and its answer bar.
    private var questionLayer: some View {
        VStack(spacing: 0) {
            if ask.kind == .review {
                reviewLayout
            } else {
                ScrollView {
                    VStack(alignment: .leading, spacing: 14) {
                        topSections
                        kindBody
                        if takesNote { noteView }
                    }
                    .padding(14)
                    .frame(maxWidth: .infinity, alignment: .leading)
                }
            }
            Divider()
            if showsSpecReview, let specReview = shownSpecReview, specReview.hasQuestions {
                SpecReviewQuestionsPanel(model: specReview, drawerHeight: layerHeight) { questionCard }
                Divider()
            }
            if !ask.isOpen {
                SpecReviewUnsentComments(writes: asks.markWrites, askID: ask.id, drawerHeight: layerHeight)
            } else if let specReview = shownSpecReview {
                SpecReviewFailedComments(model: specReview, drawerHeight: layerHeight)
            }
            OwnerAskAnswerBar(
                asks: asks,
                ask: ask,
                showsVerdicts: !showsSpecReview,
                specReview: showsSpecReview ? shownSpecReview : nil,
                statusLine: OwnerAskPresentation.askStatusLine(ask, replacedBy: asks.replacements[ask.projectID]?[ask.id])
            )
        }
        .onGeometryChange(for: CGFloat.self, of: { $0.size.height }, action: { layerHeight = $0 })
    }

    /// An item's **Not clear?** (spec 2026-11-27 D1): set only for a kind
    /// that shows the entry, with a CLI.
    private var explainItem: ((AskExplainItem) -> Void)? {
        AskExplainPresentation.showsEntry(kind: ask.kind, hasCLI: asks.chats != nil) ? openExplain : nil
    }

    /// **Not clear?** on an item: the keyboard leaves the question's fields
    /// before the chat covers them; its composer takes it when it shows.
    private func openExplain(_ item: AskExplainItem) {
        fieldFocus = nil
        NSApp.keyWindow?.makeFirstResponder(nil)
        let (asks, ask) = (asks, ask)
        Task { await asks.openExplain(ask, item: item) }
    }

    /// **Back to question** (or Esc): the drawer's keys work again.
    private func closeExplain() {
        asks.closeExplain(ask.id)
        leaveField()
    }

    /// The notice, the agent's header card and the question card.
    @ViewBuilder
    private var topSections: some View {
        askHeader
        if !ask.payload.questions.isEmpty { questionCard }
    }

    private var questionCard: some View {
        QuestionPartView(card: ChatQuestionCard(questions: ask.payload.questions), draft: questionDraft)
            .environment(\.chatUIStyle, DesignKitChatStyle(look: .ask))
    }

    /// The notice and the agent's header card.
    @ViewBuilder
    private var askHeader: some View {
        if let notice = asks.answerNotices[ask.id] {
            noticeRow(notice)
        }
        OwnerAskHeaderCard(
            ask: ask,
            showDiff: ask.kind == .review && ask.previousAskID != nil ? { showingDiff = true } : nil,
            focusAction: focusAction
        )
    }

    /// Under the spec review screen a field's ⌘↩ never answers the ask (spec 2026-10-28 §5): only the key catcher
    /// does, with no field focused.
    private var questionDraft: ChatQuestionDraft {
        Self.questionDraft(
            askID: ask.id, picks: picksBinding, editable: editable,
            onKey: SpecReviewPresentation.fieldAnswersAsk(screenUp: showsSpecReview) ? pressAnswerKey : nil,
            fieldFocus: fieldFocus, stop: keys.shownStop, onLeaveField: leaveField,
            explain: explainItem.map { open in (ask, open) }
        )
    }

    /// The ask's questions on ChatUI's card: the picks are the ask's draft (or its answer) and the answer bar sends
    /// them. An Other… field is the multi-line editor about three lines tall, whose ⌘↩ (⌘⇧↩) presses the ask's answer
    /// buttons and Esc leaves it; the question under the keyboard cursor is outlined, and an option names its digit
    /// (board #412). With `explain` each question of `ask` ends with its **Not clear?**, inside the block the cursor
    /// outlines (spec 2026-11-27 D2).
    static func questionDraft(
        askID: Int64? = nil,
        picks: Binding<[String: ChatQuestionAnswer.Entry]>,
        editable: Bool,
        onKey: ((Bool) -> Void)?,
        fieldFocus: OwnerAskFieldFocus?,
        stop: OwnerAskKeyStop?,
        onLeaveField: (() -> Void)?,
        explain: (ask: OwnerAsk, open: (AskExplainItem) -> Void)?
    ) -> ChatQuestionDraft {
        ChatQuestionDraft(
            picks: picks,
            editable: editable,
            otherField: { question, text in
                AnyView(CommentTextEditor(
                    text: text, draftKey: "\(askID ?? 0)/\(question.id)", placeholder: QuestionPartView.otherPlaceholder,
                    minHeight: CommentTextEditor.formMinHeight, maxHeight: CommentTextEditor.formMaxHeight,
                    onSubmit: onKey.map { onKey in { onKey(false) } },
                    onShiftSubmit: onKey.map { onKey in { onKey(true) } },
                    onCancel: onLeaveField,
                    focusRequest: OwnerAskFieldFocus.request(fieldFocus, for: .question(question.id))
                ))
            },
            decorate: { question, body in
                let block = Group {
                    if let explain, let entry = explainEntry(for: question, in: explain.ask, open: explain.open) {
                        VStack(alignment: .leading, spacing: Spacing.compact) {
                            body
                            entry
                        }
                    } else {
                        body
                    }
                }
                return AnyView(block.ownerAskKeyCursor(stop == .question(question.id)).id(OwnerAskKeyStop.question(question.id)))
            },
            optionHelp: { index in
                editable && index < 9 ? "Press \(index + 1) to pick (Tab moves between questions)" : ""
            }
        )
    }

    /// Opens the chat about `question`, by its position in `ask` (never its
    /// free-text id); nil when the question is not in the ask.
    static func explainAction(
        for question: ChatQuestion, in ask: OwnerAsk, open: @escaping (AskExplainItem) -> Void
    ) -> (() -> Void)? {
        explainEntry(for: question, in: ask, open: open)?.action
    }

    /// `question`'s **Not clear?**, opening it by its position in `ask`; nil
    /// when the question is not in the ask.
    private static func explainEntry(
        for question: ChatQuestion, in ask: OwnerAsk, open: @escaping (AskExplainItem) -> Void
    ) -> AskExplainEntry? {
        guard let item = AskExplainItem.forQuestion(id: question.id, in: ask) else { return nil }
        return AskExplainEntry(item: item) { open(item) }
    }

    private var hasTopSections: Bool {
        asks.answerNotices[ask.id] != nil || !OwnerAskPresentation.summaryParts(for: ask).isEmpty
            || !ask.payload.focus.isEmpty || !ask.changes.isEmpty
            || ask.previousAskID != nil || !ask.payload.questions.isEmpty
    }

    /// A review's document scrolls by itself (a snapshot may be 2 MiB, too
    /// much for a SwiftUI scroll view): the top sections scroll above it in
    /// at most 40% of the height, the note sits below it.
    @ViewBuilder
    private var reviewLayout: some View {
        let mode = specReviewMode
        if mode == .loading {
            Color.clear
        } else if let specReview, mode == .review {
            // The ask's own header sits on Summary, its questions above the
            // verdicts (`questionLayer`): the answer the screen sends
            // carries their answers (and the margin comments made under
            // Read the spec).
            SpecReviewView(model: specReview, onReadSpec: { showClassic = true }, askContext: { askHeader })
                .environment(\.specReviewThreads, specReview.threads)
        } else {
            if let specReview, case let .classic(strip?) = mode {
                SpecReviewDrawerStrip(model: specReview, strip: strip) { showClassic = false }
                .padding(.horizontal, Spacing.medium)
                .padding(.vertical, Spacing.regular)
                Divider()
            }
            classicReviewLayout
        }
    }

    /// Opens the spec review of an open review ask: its row and marks, then
    /// the model follows the reviewer (`followReviewer`: a missing row is
    /// looked for again a few times, the poll while it runs). A row that
    /// turns up later leaves the classic view in place.
    private func loadSpecReview() async {
        specReview?.stopPolling()
        specReview = nil
        showClassic = false
        specReviewLoadedFor = nil
        guard specReviewApplies, let cli = vm.cli else { return }
        let model = SpecReviewModel(ask: ask, dbPool: vm.dbPool, cli: cli, asks: asks, chats: appState?.embeddedChatCenter,
                                    chatWrites: appState?.chatWrites ?? .notReady,
                                    threadCenter: appState?.specReviewThreadCenter)
        await model.load()
        guard !Task.isCancelled else { return }
        specReview = model
        showClassic = model.row == nil
        specReviewLoadedFor = ask.id
        await model.followMarkWrites()
        await model.followReviewer()
    }

    private var classicReviewLayout: some View {
        GeometryReader { geometry in
            VStack(spacing: 0) {
                if hasTopSections {
                    ScrollView {
                        VStack(alignment: .leading, spacing: 14) { topSections }
                            .padding(14)
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .onGeometryChange(for: CGFloat.self, of: { $0.size.height }, action: { topHeight = $0 })
                    }
                    .frame(height: min(topHeight, geometry.size.height * 0.4))
                    Divider()
                }
                OwnerAskReviewBody(asks: asks, ask: ask, editable: editable, scrollTarget: scrollTarget, commentStep: commentStep)
                if editable || !note.isEmpty {
                    Divider()
                    noteView.padding(.horizontal, 14).padding(.vertical, 8)
                }
            }
        }
    }

    /// ⌘↩ / ⌘⇧↩ (`shift`) from a field or `OwnerAskKeyCatcher` (owner ask
    /// #90): the answer button the key names, pressed as a click would —
    /// nothing while it is off.
    private func pressAnswerKey(_ shift: Bool) {
        ComposedText.commit()
        if showsSpecReview {
            shownSpecReview?.pressKey(shift: shift)
            return
        }
        asks.pressKey(on: ask, shift: shift)
    }

    /// Esc in a drawer field: the keyboard leaves it, back to the drawer's
    /// keys (board #412).
    private func leaveField() {
        NSApp.keyWindow?.makeFirstResponder(nil)
        asks.setDrawerKeysActive(true, projectID: ask.projectID)
    }

    /// A review's focus item jumps to its place once the snapshot is
    /// rendered; one not in it gets no link. From the spec review screen
    /// the jump opens Read the spec first.
    private func focusAction(_ focus: OwnerAskFocus) -> (() -> Void)? {
        guard ask.kind == .review, let range = asks.reviewDocuments.range(of: focus, askID: ask.id) else { return nil }
        return {
            showClassic = true
            scrollTarget = DocumentScrollTarget(offset: range.location)
        }
    }

    private func noticeRow(_ notice: OwnerAsksViewModel.AnswerNotice) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 6) {
            Image(systemName: notice == .withdrawn ? "exclamationmark.triangle" : "checkmark.circle")
                .foregroundStyle(notice == .withdrawn ? .orange : .green)
            Text(asks.noticeText(notice, ask: ask)).font(.callout).fixedSize(horizontal: false, vertical: true)
            Spacer(minLength: 0)
            Button("Dismiss") { asks.dismissNotice(askID: ask.id) }
                .controlSize(.small)
        }
        .padding(8)
        .background(Color.secondary.opacity(0.08), in: RoundedRectangle(cornerRadius: 8))
    }

    // MARK: - Body by kind

    @ViewBuilder
    private var kindBody: some View {
        switch ask.kind {
        case .review: EmptyView() // `reviewLayout`
        case .check:
            OwnerAskChecklistBody(
                askID: ask.id,
                items: ask.payload.checklist,
                marks: marks,
                notes: checkNotes,
                editable: editable,
                mark: { id, state in asks.editDraft(ask.id) { $0.checks[id] = state } },
                setNote: { id, text in asks.editDraft(ask.id) { $0.checkNotes[id] = text } },
                onKey: pressAnswerKey,
                keyboardStop: keys.shownStop,
                fieldFocus: fieldFocus,
                onLeaveField: leaveField,
                explain: explainItem
            )
        case .question: EmptyView()
        // An open folder suggestion answers on its card (#2003, §6.7); a
        // closed one shows the answer line it got as its note.
        case .folder:
            if ask.isOpen || asks.heldFolderAsks[ask.id] != nil, let suggestion = ask.folderSuggestion {
                FolderSuggestionAskCard(vm: vm, ask: ask, suggestion: suggestion)
            }
        }
    }

    /// A folder suggestion takes no typed note: its card's three answers say it all.
    private var takesNote: Bool { ask.kind != .folder || !ask.isOpen }

    @ViewBuilder
    private var noteView: some View {
        if editable {
            CommentTextEditor(
                text: Binding(get: { asks.drafts.askDraft(for: ask.id).note }, set: { text in asks.editDraft(ask.id) { $0.note = text } }),
                draftKey: ask.id,
                placeholder: "Note for the agent (optional)",
                minHeight: CommentTextEditor.formMinHeight,
                maxHeight: CommentTextEditor.formMaxHeight,
                onSubmit: { pressAnswerKey(false) },
                onShiftSubmit: { pressAnswerKey(true) },
                onCancel: leaveField,
                focusRequest: OwnerAskFieldFocus.request(fieldFocus, for: .note)
            )
            .ownerAskKeyCursor(keys.shownStop == .note)
            .help("Tab to the note, Return to write in it, Esc to leave it")
            .id(OwnerAskKeyStop.note)
        } else if !note.isEmpty {
            VStack(alignment: .leading, spacing: 2) {
                Text("Note").font(.caption.weight(.semibold)).foregroundStyle(.secondary)
                MarkdownView(text: note, lineBreaks: true)
            }
        }
    }

    // MARK: - What the body shows: the draft, or a closed ask's answer

    private var picksBinding: Binding<[String: ChatQuestionAnswer.Entry]> {
        if let answer = ask.answer { return .constant(OwnerAskPresentation.answerPicks(from: answer)) }
        let (asks, id) = (asks, ask.id)
        return Binding(get: { asks.drafts.askDraft(for: id).picks }, set: { picks in asks.editDraft(id) { $0.picks = picks } })
    }

    private var marks: [String: OwnerAskAnswer.CheckState] {
        ask.answer.map(OwnerAskPresentation.answerMarks(from:)) ?? asks.drafts.askDraft(for: ask.id).checks
    }

    private var checkNotes: [String: String] {
        ask.answer.map(OwnerAskPresentation.answerNotes(from:)) ?? asks.drafts.askDraft(for: ask.id).checkNotes
    }

    private var note: String {
        ask.answer?.note ?? asks.drafts.askDraft(for: ask.id).note
    }
}

extension EnvironmentValues {
    /// Set by `OwnerAskDrawerHost` on its content while the drawer covers it
    /// (expanded, or a pane too narrow for both), and by `WorkspaceSplitView`
    /// on the pane whose place the drawer has: a terminal in it takes no
    /// focus (`TerminalHostAttachment.needsFocus`).
    @Entry var askDrawerCovers = false
    /// The drawer is in a split's slot: the split's divider resizes it.
    @Entry var askDrawerInSplit = false
    @Entry var askDrawerRoom = OwnerAskDrawerRoom.pane
}

/// Where a pane's drawer needs its room to open by itself.
enum OwnerAskDrawerRoom: Hashable {
    /// A pane alone: beside its content.
    case pane
    /// In a split: in the other pane's place, as `WorkspaceSplitView` measures.
    case page(fits: Bool)

    func fits(paneWidth: CGFloat) -> Bool {
        switch self {
        case .pane: OwnerAskDrawerLayout.fitsBeside(total: paneWidth)
        case let .page(fits): fits
        }
    }
}
