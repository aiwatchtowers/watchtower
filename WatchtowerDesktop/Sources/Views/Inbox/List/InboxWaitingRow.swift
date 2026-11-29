import SwiftUI
import WatchtowerCore
import WatchtowerInterface

/// A Waiting for you row (mockup §1): the Workbench's ask row
/// (`PanelAskRow`) over a list entry — its kind's symbol, the title with its
/// meta, the next step in its tint, then the description. The selected row
/// shows its kind's inline buttons, as the Workbench's first ask does.
struct InboxWaitingRow: View {
    let vm: ActionStripViewModel
    let entry: InboxListEntry
    let isSelected: Bool
    var onCardAction: (InboxCardCommand) -> Void = { _ in }
    let open: () -> Void

    var body: some View {
        PanelAskRow(
            symbol: entry.symbol,
            symbolTint: entry.tint.color,
            title: entry.title,
            meta: entry.meta,
            nextStep: entry.nextStep ?? "",
            nextStepTint: entry.statusTone.color,
            context: entry.detail,
            isSelected: isSelected,
            showsActions: isSelected,
            openModifier: InboxRowMenuModifier(vm: vm, entry: entry, onCardAction: onCardAction),
            open: open,
            titleAccessory: { EmptyView() },
            actions: { InboxWaitingRowActions(vm: vm, entry: entry, onCardAction: onCardAction) }
        )
    }
}

/// The selected waiting row's buttons, per kind, each on an `inbox.act` path
/// the card already has (no new verbs):
/// - an approval: Approve and Reject while it may be decided here
///   (`canDecideInline`: not a Confluence edit nor a connector call), its
///   failed step (Retry or Dismiss, `InboxListEntry`'s own), and Discuss…;
/// - a reminder: Done and Snooze 1h;
/// - a thread row (P3b): Reply…, and its row's own Done, Dismiss or verdicts
///   (`InboxRefRowModel`), on that row only.
struct InboxWaitingRowActions: View {
    let vm: ActionStripViewModel
    let entry: InboxListEntry
    var onCardAction: (InboxCardCommand) -> Void = { _ in }

    var body: some View {
        let card = vm.feedCard(entry.cardID)
        HStack(spacing: Spacing.regular) {
            if let card, card.approval != nil || card.cardKind == .approvalNative {
                approvalButtons(card)
            } else if let card, entry.refKey == nil, card.cardKind == .reminder {
                reminderButtons(card)
            } else if let facts = refFacts(card) {
                threadButtons(facts)
            }
            Spacer(minLength: 0)
        }
        .controlSize(.small)
    }

    // MARK: - An approval

    @ViewBuilder
    private func approvalButtons(_ card: Card) -> some View {
        let id = InboxRowActions.actionID(card)
        let record = id.flatMap { id in vm.actionRows.first { $0.id == id } }
        let busy = id.map { vm.actionFeed.inFlight.contains($0) } ?? false
        if entry.canDecideInline, let id {
            Button("Approve") {
                guard let record else { return }
                Task { await vm.approve(id, shownArgs: record.argsJSON) }
            }
            .buttonStyle(.kitPrimary)
            .disabled(record == nil || busy)
            Button("Reject") { Task { await vm.reject(id) } }
                .buttonStyle(.kitSecondary)
                .disabled(busy)
        }
        if let id, entry.nextStep == TowerText.retry {
            Button(TowerText.retry) { Task { await vm.retry(id) } }
                .buttonStyle(.kitSecondary)
                .disabled(busy)
        }
        if let id, entry.nextStep == InboxRowActions.dismissStep {
            Button(InboxRowActions.dismissStep) { Task { await vm.dismiss(id) } }
                .buttonStyle(.kitQuiet)
                .disabled(busy)
        }
        Button("Discuss…") { onCardAction(InboxRowActions.discuss(card, entry: entry)) }
            .buttonStyle(.kitQuiet)
    }

    // MARK: - A reminder

    @ViewBuilder
    private func reminderButtons(_ card: Card) -> some View {
        if let id = Int64(card.id.dropFirst()) {
            let busy = vm.isWriting(reminder: id)
            Button("Done") { Task { await vm.markReminderDone(id) } }
                .buttonStyle(.kitPrimary)
                .disabled(busy)
            Button("Snooze 1h") {
                let until = ISO8601DateFormatter().string(from: Date().addingTimeInterval(3600))
                Task { await vm.snoozeReminder(id, until: until) }
            }
            .buttonStyle(.kitQuiet)
            .disabled(busy)
        }
    }

    // MARK: - A thread row (P3b)

    @ViewBuilder
    private func threadButtons(_ facts: RefFacts) -> some View {
        let model = InboxRefRowModel(facts: facts, platform: .mac, grants: Grants(permissions: true, typing: true))
        let busy = vm.isWritingEntry(entry.id)
        if facts.kind == .inboxItem, model.canReply, !facts.replyWaiting {
            Button("Reply…") {
                // The composer opens at once, in the card the row stands for.
                vm.startReply(Int(facts.id))
                Task { await vm.selectListEntry(entry.id, byOwner: true) }
            }
            .buttonStyle(.kitPrimary)
        }
        ForEach(InboxRowActions.threadPresses(model), id: \.label) { press in
            threadButton(press).disabled(busy)
        }
    }

    /// Dismiss is the quiet one, as the mockup's grey Dismiss.
    @ViewBuilder
    private func threadButton(_ press: InboxRowActions.ThreadPress) -> some View {
        let button = Button(press.label) { Task { await vm.pressThread(entry.id, verb: press.verb) } }
        if press.verb == .dismiss {
            button.buttonStyle(.kitQuiet)
        } else {
            button.buttonStyle(.kitSecondary)
        }
    }

    private func refFacts(_ card: Card?) -> RefFacts? {
        guard let card, let key = entry.refKey else { return nil }
        return card.refFacts.first { InboxRefRowModel.key($0) == key }
    }
}

/// What the row's buttons and its context menu share.
enum InboxRowActions {
    /// `InboxListEntry`'s failed connector call's step (WatchtowerInterface's
    /// `TowerText.dismiss`, internal there).
    static let dismissStep = "Dismiss"

    /// The proposal an approval card decides: its own (`a<id>`), or the
    /// recipe's card's one action ref.
    static func actionID(_ card: Card) -> Int64? {
        if card.id.first == "a" { return Int64(card.id.dropFirst()) }
        return card.refFacts.first { $0.kind == .action }?.id
    }

    /// Discuss…: AI Chat with the card attached and its first message in the
    /// composer, not sent.
    static func discuss(_ card: Card, entry: InboxListEntry) -> InboxCardCommand {
        let selection: InboxSelection = actionID(card).map(InboxSelection.proposal)
            ?? (Int64(card.id.dropFirst()).map(InboxSelection.output) ?? .output(0))
        let subject = InboxCardSubject(
            selection: selection, title: entry.title, provenance: entry.meta, body: entry.detail,
            link: card.link, priority: card.priority.isEmpty ? "medium" : card.priority)
        return .chat(subject, message: InboxCardTexts.discussMessage(subject))
    }

    /// A thread row's own presses, with the words the mockup gives them
    /// (Done, Dismiss); a snooze (it needs a time) and Make a Task stay in
    /// the card.
    struct ThreadPress: Equatable {
        let label: String
        let verb: RefVerb
    }

    static func threadPresses(_ model: InboxRefRowModel) -> [ThreadPress] {
        model.buttons.filter { $0.enabled && !$0.inMore }.compactMap { button in
            guard let verb = button.verb else { return nil }
            switch button.action {
            case .done, .check: return ThreadPress(label: "Done", verb: verb)
            case .hide: return ThreadPress(label: dismissStep, verb: verb)
            case .approve, .reject, .notNow: return ThreadPress(label: button.label, verb: verb)
            default: return nil
            }
        }
    }
}

extension InboxTone {
    /// The row hue on the Mac (D10): muted kit tones; blue is also the unread dot's.
    var color: Color {
        switch self {
        case .amber: Tone.amber
        case .blue: Tone.status("blue")
        case .purple: Tone.status("purple")
        case .green: Tone.status("green")
        case .teal: Tone.status("teal")
        case .pink: Color.pink
        case .tertiary: Color.secondary
        }
    }
}
