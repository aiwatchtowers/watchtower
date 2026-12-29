import SwiftUI
import WatchtowerCore
import WatchtowerInterface

/// The card pane's status bar (Inbox redesign mockup §1, §2, §7), the
/// Workbench session strip's bar (`KitPaneStrip`): the card's dot and its
/// crumbs ("Needs approval · agent · workbench acme-api · 12 min"; the brief
/// adds "‹ Fri 27"), then the kind's buttons drawn as the strip's bordered
/// toggles, the primary last ("Discuss in Chat · Reject · Approve"). Each
/// button is one the selected list row offers (`InboxWaitingRowActions`), on
/// the same path, so the pane and the row never disagree.
struct InboxCardStatusBar: View {
    let vm: ActionStripViewModel
    var onCardAction: (InboxCardCommand) -> Void = { _ in }
    /// What a card adds at the trailing edge before its buttons (Idea finder's New Idea and Mining…).
    var trailingExtra: AnyView?

    var body: some View {
        KitPaneStrip {
            PanelDotView(dot: dot, label: dotLabel)
            Text(vm.cardCrumbs.joined(separator: " · "))
                .foregroundStyle(.secondary)
                .lineLimit(1)
                .truncationMode(.tail)
                .layoutPriority(-1)
            if let previous = vm.previousBriefDay {
                Button(previous.label) {
                    Task { await vm.openPreviousDay() }
                }
                .buttonStyle(.kitQuiet)
                .fixedSize()
                .help("Open the day before")
            }
        } trailing: {
            if let trailingExtra { trailingExtra }
            if !vm.selectedCardGone, let entry = vm.paneEntry, let card = vm.selectedCard {
                InboxCardStatusActions(vm: vm, entry: entry, card: card, onCardAction: onCardAction)
            }
        }
    }

    private var dot: PanelDot {
        guard !vm.selectedCardGone, let entry = vm.paneEntry else { return .hollow }
        switch entry.dot {
        case .waiting: return .filled(InboxTone.amber.color)
        case .unread: return .filled(InboxTone.blue.color)
        case .read: return .hollow
        }
    }

    private var dotLabel: String? {
        guard !vm.selectedCardGone, let entry = vm.paneEntry else { return nil }
        switch entry.dot {
        case .waiting: return "Waiting for you"
        case .unread: return "Unread"
        case .read: return nil
        }
    }
}

/// The selected card's buttons in the status bar, per kind, primary last:
/// - an approval: Discuss in Chat only. Its decision (Approve with an
///   edited draft's patch, a Slack workspace pick, Open Draft, the sign-in
///   wait; Reject; a failed one's Retry or Dismiss) is the card body's
///   (`MacAgentActionCard`), which alone knows the draft — a deviation from
///   mockup §1's Reject · Approve in the bar (fix round 1 ruling);
/// - a reminder: Snooze 1h (the Workbench's secondary pill), then Done;
/// - a thread row (P3b): its own presses, then Reply… when it can be replied to;
/// - an artifact: Discuss in Chat.
/// The brief, the legacy cards and a message the rules fold carry their
/// buttons in the card itself.
struct InboxCardStatusActions: View {
    let vm: ActionStripViewModel
    let entry: InboxListEntry
    let card: Card
    var onCardAction: (InboxCardCommand) -> Void = { _ in }

    var body: some View {
        if card.approval != nil || card.cardKind == .approvalNative {
            approvalButtons
        } else if entry.refKey == nil, ActionStripViewModel.isReminder(card) {
            reminderButtons
        } else if card.group != .folded, let facts = refFacts {
            threadButtons(facts)
        } else if entry.refKey == nil, card.cardKind == .artifact, card.id.first == "o" {
            InboxStripButton(title: Self.discussInChat) { onCardAction(InboxRowActions.discuss(card, entry: entry)) }
        }
    }

    static let discussInChat = "Discuss in Chat"

    // MARK: - An approval

    private var approvalButtons: some View {
        InboxStripButton(title: Self.discussInChat) { onCardAction(InboxRowActions.discuss(card, entry: entry)) }
    }

    // MARK: - A reminder

    @ViewBuilder
    private var reminderButtons: some View {
        if let id = ActionStripViewModel.reminderID(card) {
            let busy = vm.isWriting(reminder: id)
            Button("Snooze 1h") {
                let until = ISO8601DateFormatter().string(from: vm.clock().addingTimeInterval(3600))
                Task { await vm.snoozeReminder(id, until: until) }
            }
            .buttonStyle(.kitSecondary)
            .fixedSize()
            .disabled(busy)
            InboxStripButton(title: "Done") { Task { await vm.markReminderDone(id) } }.disabled(busy)
        }
    }

    // MARK: - A thread row (P3b)

    @ViewBuilder
    private func threadButtons(_ facts: RefFacts) -> some View {
        let model = InboxRefRowModel(facts: facts, platform: .mac, grants: Grants(permissions: true, typing: true))
        let busy = vm.isWritingEntry(entry.id)
        let replies = InboxRowActions.replies(facts, model: model)
        let presses = InboxRowActions.threadPresses(model)
        // The row's prominent press goes last when there is no Reply.
        let ordered = replies || presses.isEmpty ? presses : Array(presses.dropFirst()) + [presses[0]]
        ForEach(ordered, id: \.label) { press in
            InboxStripButton(title: press.label) { Task { await vm.pressThread(entry.id, verb: press.verb) } }
                .disabled(busy)
        }
        if replies {
            InboxStripButton(title: "Reply…") { vm.startReply(Int(facts.id)) }
        }
    }

    private var refFacts: RefFacts? {
        guard let key = entry.refKey else { return nil }
        return card.refFacts.first { InboxRefRowModel.key($0) == key }
    }
}

/// One status bar button: the Workbench session strip's bordered toggle
/// (`WorkbenchSessionStrip`'s mode button), never lit, since it is an
/// action and not a state.
struct InboxStripButton: View {
    let title: String
    var help: String?
    let action: () -> Void

    var body: some View {
        KitStripToggle(title, isOn: Binding(get: { false }, set: { _ in action() }), help: help ?? title)
            .segmentCapsule()
            .fixedSize()
            // An action, not a state: VoiceOver reads a button.
            .accessibilityRemoveTraits(.isToggle)
            .accessibilityAddTraits(.isButton)
    }
}
