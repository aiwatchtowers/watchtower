import AppKit
import SwiftUI
import WatchtowerCore

/// The top of the session panel (spec 2026-10-03 Part 8): "Waiting for you
/// (N)", every open ask of the workbench oldest first — kind, title,
/// next step, session and age. A click puts the ask's session on screen and opens the
/// drawer on it (`WorkbenchesViewModel.showAsk`). The closed asks filed
/// from outside the app, and those of automation runs, have no session
/// row: their "N closed" sits here.
/// A or ⌃⌘A on the page (board #412) gives the oldest card the keyboard; a
/// card holding it — its title part, never its Reply field — takes
/// `OwnerAskCardKeys`. A click never gives a card the keyboard (the
/// terminal keeps it); Tab reaches one with keyboard navigation on.
struct OwnerAskStackSection: View {
    /// Past this the rows scroll, so a long stack never pushes the
    /// session list off the panel.
    static let maxRowsHeight: CGFloat = 220

    let vm: WorkbenchesViewModel
    let project: Workbench
    @State private var rowsHeight: CGFloat = 0
    @FocusState private var focusedAsk: Int64?

    var body: some View {
        let asks = vm.asks
        let stack = asks.stack(projectID: project.id)
        let outsideClosed = asks.closedCounts[project.id]?[nil] ?? 0
        let automationClosed = asks.closedAutomationCounts[project.id] ?? 0
        let notices = asks.quickNotices(projectID: project.id)
        let heldFolders = asks.heldFolderCards(projectID: project.id)
        let inReview = vm.specReviewLoop?.hidden.filter { $0.projectID == project.id } ?? []
        if !stack.asks.isEmpty || !notices.isEmpty || !heldFolders.isEmpty || outsideClosed > 0 || automationClosed > 0
            || !inReview.isEmpty || asks.loadErrors[project.id] != nil {
            VStack(alignment: .leading, spacing: 2) {
                if !stack.asks.isEmpty {
                    Text("Waiting for you (\(stack.count))")
                        .sidebarSectionLabel()
                        .padding(.horizontal, Spacing.medium)
                        .accessibilityAddTraits(.isHeader)
                        .help(Self.keysHint)
                    ScrollView {
                        VStack(alignment: .leading, spacing: 2) {
                            ForEach(stack.asks) { ask in
                                if let suggestion = ask.folderSuggestion {
                                    // The agent's folder suggestion answers on its own card (#2003, §6.7);
                                    // it is a keyboard stop like every other row (A, ⌃⌘A, J/K, Return).
                                    FolderSuggestionAskCard(vm: vm, ask: ask, suggestion: suggestion)
                                        .modifier(OwnerAskCardFocus(focus: $focusedAsk, value: ask.id, keys: cardKeys(ask, stack: stack)))
                                        .padding(.horizontal, Spacing.small)
                                } else {
                                    OwnerAskStackRow(
                                        vm: vm,
                                        ask: ask,
                                        sessionTitle: vm.askSessionTitle(ask),
                                        isSelected: asks.drawerAskIDs[project.id] == ask.id,
                                        cardFocus: OwnerAskCardFocus(focus: $focusedAsk, value: ask.id, keys: cardKeys(ask, stack: stack))
                                    ) {
                                        Task { await vm.showAsk(ask.id, projectID: project.id) }
                                    }
                                }
                            }
                        }
                        .onGeometryChange(for: CGFloat.self, of: { $0.size.height }, action: { rowsHeight = $0 })
                    }
                    .frame(height: min(rowsHeight, Self.maxRowsHeight))
                }
                // Folder cards answered with a failed add: their reason, until OK.
                ForEach(heldFolders) { ask in
                    if let suggestion = ask.folderSuggestion {
                        FolderSuggestionAskCard(vm: vm, ask: ask, suggestion: suggestion).padding(.horizontal, Spacing.small)
                    }
                }
                // Spec and plan asks still between the reviewer and the author.
                if !inReview.isEmpty {
                    Text("Reviewer and author (\(inReview.count))")
                        .sidebarSectionLabel()
                        .padding(.horizontal, Spacing.medium)
                        .padding(.top, stack.asks.isEmpty ? 0 : Spacing.small)
                        .accessibilityAddTraits(.isHeader)
                    ForEach(inReview) { SpecReviewLoopStackRow(vm: vm, loop: $0) }
                }
                // Quick answers' notices, where the owner tapped.
                ForEach(notices) { notice in
                    OwnerAskQuickNoticeRow(vm: vm, notice: notice).padding(.horizontal, Spacing.medium)
                }
                if outsideClosed > 0 {
                    OwnerAskClosedButton(vm: vm, projectID: project.id, sessionID: nil, count: outsideClosed,
                                         title: OwnerAskStack.outsideTheAppTitle)
                        .padding(.horizontal, Spacing.medium)
                }
                if automationClosed > 0 {
                    OwnerAskClosedButton(vm: vm, projectID: project.id, sessionID: nil, automations: true,
                                         count: automationClosed, title: OwnerAskStack.automationsTitle)
                        .padding(.horizontal, Spacing.medium)
                }
                if let error = asks.loadErrors[project.id] {
                    Text(error)
                        .font(.caption2)
                        .foregroundStyle(.red)
                        .padding(.horizontal, Spacing.medium)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
            .padding(.top, 4)
            .padding(.bottom, 6)
            .onChange(of: asks.stackKeyboardRequest, initial: true) { _, _ in
                guard asks.takeStackKeyboardRequest(projectID: project.id) else { return }
                // On the next turn: a section shown by the same key (the
                // panel was hidden) takes no focus in its first update.
                let first = stack.asks.first?.id
                DispatchQueue.main.async { focusedAsk = first }
            }
        }
    }

    static let keysHint = "⌃⌘A, or A with no field focused, comes here; then J / K or ↓ / ↑ move, 1–3 answer a Quick ask, Return opens"

    private func cardKeys(_ ask: OwnerAsk, stack: OwnerAskStack) -> OwnerAskCardKeys {
        let projectID = project.id
        return OwnerAskCardKeys(vm: vm, ask: ask) {
            focusedAsk == ask.id
        } open: { [vm] in
            Task { await vm.showAskFromKeyboard(ask.id, projectID: projectID) }
        } release: {
            focusedAsk = nil
            OwnerAskCardKeys.releaseKeyboard()
        } move: { forward in
            guard let other = forward ? stack.next(after: ask.id) : stack.previous(before: ask.id) else { return false }
            focusedAsk = other.id
            return true
        }
    }
}

/// One waiting ask: its kind's icon, title, then its number (board #500,
/// so "ask #145" in a terminal finds its row) · next step (board #366,
/// "Answer 2 questions") · session · age. A Quick ask (spec 2026-10-10
/// Part 9.2) adds the banner's one-tap row under it; one raised from the
/// terminal's question says "From chat · N min".
private struct OwnerAskStackRow: View {
    let vm: WorkbenchesViewModel
    let ask: OwnerAsk
    let sessionTitle: String
    let isSelected: Bool
    let cardFocus: OwnerAskCardFocus<Int64?>
    let open: () -> Void

    var body: some View {
        let quickRow = OwnerAskQuickRow(ask: ask)
        // A Quick ask's one-tap row shows on every row, selected or not.
        PanelAskRow(
            symbol: OwnerAskPresentation.askKindIcon(ask.kind),
            symbolTint: .accentColor,
            symbolLabel: OwnerAskPresentation.askKindLabel(ask.kind),
            title: ask.title,
            meta: "",
            linePrefix: Text.askNumber(ask.id),
            nextStep: OwnerAskPresentation.nextStep(for: ask),
            nextStepTint: .accentColor,
            context: caption,
            isSelected: isSelected,
            showsActions: quickRow != nil,
            openModifier: OpenButtonExtras(vm: vm, ask: ask, cardFocus: cardFocus),
            open: open
        ) {
            if ask.origin == .chat { OwnerAskChatMark(askedAt: ask.chatAskedAt) }
        } actions: {
            if let quickRow { OwnerAskQuickActions(vm: vm, ask: ask, row: quickRow) }
        }
    }

    private var caption: String {
        let age = TimeFormatting.shortAge(from: ask.createdAt, now: Date())
        return [sessionTitle, age].compactMap(\.self).joined(separator: " · ")
    }
}

/// The stack row's open button only (never its Quick buttons): Dismiss Ask
/// on a right-click, and the keyboard (`OwnerAskCardFocus`).
private struct OpenButtonExtras: ViewModifier {
    let vm: WorkbenchesViewModel
    let ask: OwnerAsk
    let cardFocus: OwnerAskCardFocus<Int64?>

    func body(content: Content) -> some View {
        content
            .contextMenu {
                Button("Dismiss Ask") { Task { await vm.answerQuick(ask, with: .dismissal) } }
            }
            .modifier(cardFocus)
    }
}

/// The part of a banner or stack card that takes the keyboard (board #412):
/// its title, never its Reply field. Only from Tab with keyboard
/// navigation on or from A / ⌃⌘A (`.activate`): a click leaves the
/// keyboard where it was, the terminal included.
struct OwnerAskCardFocus<Value: Hashable>: ViewModifier {
    let focus: FocusState<Value>.Binding
    let value: Value
    let keys: OwnerAskCardKeys

    func body(content: Content) -> some View {
        content
            .focusable(interactions: .activate)
            .focused(focus, equals: value)
            .onKeyPress(phases: .down) { press in
                keys.press(OwnerAskKeyMap.Press(press)) ? .handled : .ignored
            }
    }
}

/// A spec or plan ask the reviewer and the author are still going over
/// (hidden until the loop ends): its title, round, and **Show Now**, which
/// ends the loop and puts the ask in the stack at once.
private struct SpecReviewLoopStackRow: View {
    let vm: WorkbenchesViewModel
    let loop: SpecReviewLoopQueries.HiddenLoop
    @State private var showing = false

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.compact) {
            Image(systemName: "arrow.triangle.2.circlepath")
                .foregroundStyle(.secondary)
                .frame(width: IconSize.composer)
                .accessibilityHidden(true)
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text(loop.title).lineLimit(1).truncationMode(.tail)
                Text("ask #\(loop.askID) · \(loop.docType == "plan" ? "plan" : "spec") · round \(loop.round)")
                    .font(.caption2)
                    .foregroundStyle(.secondary)
                // The round's line was not confirmed: it is not sent again (P25).
                if vm.specReviewLoop?.unknownAsks.contains(loop.askID) == true {
                    Text(SessionLineDelivery.reviewUnknownNote)
                        .font(.caption2)
                        .foregroundStyle(.secondary)
                }
            }
            Spacer(minLength: Spacing.small)
            if showing {
                ProgressView().controlSize(.mini)
            } else {
                Button("Show Now", action: showNow)
                    .buttonStyle(.kitQuiet)
                    .controlSize(.small)
                    .help("Stop the reviewer↔author loop and open this review now, with what is settled so far")
            }
        }
        .font(.callout)
        .padding(.horizontal, Spacing.medium)
        .padding(.vertical, Spacing.tight)
    }

    private func showNow() {
        showing = true
        Task {
            if await vm.specReviewLoop?.showNow(askID: loop.askID) == true {
                await vm.asks.load(projectID: loop.projectID)
                await vm.showAsk(loop.askID, projectID: loop.projectID)
            }
            showing = false
        }
    }
}
