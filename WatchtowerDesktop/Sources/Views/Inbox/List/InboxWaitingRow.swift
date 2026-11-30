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
            openModifier: InboxRowMenuModifier(vm: vm, entry: entry),
            open: open,
            titleAccessory: { EmptyView() },
            actions: { InboxWaitingRowActions(vm: vm, entry: entry, onCardAction: onCardAction) }
        )
    }
}

/// The selected waiting row's buttons, per kind, each on an `inbox.act` path
/// the card already has (no new verbs). One button per row is prominent
/// (mockup §1); the rest are grey plates, Dismiss grey text.
/// - an approval: Approve only where its native card offers it
///   (`InboxRowActions.offersApprove`, STRIP-03), at the digest the row
///   showed; Reject while pending; its failed step (Retry or Dismiss,
///   `InboxListEntry`'s own); Discuss…;
/// - a reminder (native or Needs approval's recipe card): Done and Snooze 1h
///   on the reminder itself;
/// - a thread row (P3b): Reply…, and its row's own Done, Dismiss or verdicts
///   (`InboxRefRowModel`), on that row only; a refused press stays under it
///   with Retry.
struct InboxWaitingRowActions: View {
    let vm: ActionStripViewModel
    let entry: InboxListEntry
    var onCardAction: (InboxCardCommand) -> Void = { _ in }

    var body: some View {
        let card = vm.feedCard(entry.cardID)
        VStack(alignment: .leading, spacing: Spacing.small) {
            HStack(spacing: Spacing.regular) {
                if let card, card.approval != nil || card.cardKind == .approvalNative {
                    approvalButtons(card)
                } else if let card, entry.refKey == nil, ActionStripViewModel.isReminder(card) {
                    reminderButtons(card)
                } else if let facts = refFacts(card) {
                    threadButtons(facts)
                }
                Spacer(minLength: 0)
            }
            if let failure = vm.entryFailure(entry.id) {
                HStack(spacing: Spacing.regular) {
                    Text(failure).font(.caption).foregroundStyle(Tone.error).fixedSize(horizontal: false, vertical: true)
                    // Only a request the list can send again: never a dead Retry.
                    if vm.canRetryEntry(entry.id) {
                        Button("Retry") { Task { await vm.retryThread(entry.id) } }
                            .buttonStyle(.kitSecondary)
                    }
                }
            }
        }
        .controlSize(.small)
    }

    // MARK: - An approval

    @ViewBuilder
    private func approvalButtons(_ card: Card) -> some View {
        let id = InboxRowActions.actionID(card)
        let record = id.flatMap { id in vm.actionRows.first { $0.id == id } }
        let busy = id.map { vm.actionFeed.inFlight.contains($0) } ?? false
        if let id, let digest = InboxRowActions.approveDigest(entry, card: card, record: record) {
            Button("Approve") { Task { await vm.approve(id, digest: digest) } }
                .buttonStyle(.kitPrimary)
                .disabled(busy)
        }
        if let id, card.approval?.status == "pending" {
            Button("Reject") { Task { await vm.reject(id) } }
                .buttonStyle(.kitSecondary)
                .disabled(busy)
        }
        if let id, entry.nextStep == TowerText.retry {
            Button(TowerText.retry) { Task { await vm.retry(id) } }
                .buttonStyle(.kitSecondary)
                .disabled(busy)
        }
        Button("Discuss…") { onCardAction(InboxRowActions.discuss(card, entry: entry)) }
            .buttonStyle(.kitSecondary)
        if let id, entry.nextStep == InboxRowActions.dismissStep {
            InboxDismissButton { Task { await vm.dismiss(id) } }
                .disabled(busy)
        }
    }

    // MARK: - A reminder

    @ViewBuilder
    private func reminderButtons(_ card: Card) -> some View {
        if let id = ActionStripViewModel.reminderID(card) {
            let busy = vm.isWriting(reminder: id)
            Button("Done") { Task { await vm.markReminderDone(id) } }
                .buttonStyle(.kitPrimary)
                .disabled(busy)
            Button("Snooze 1h") {
                let until = ISO8601DateFormatter().string(from: Date().addingTimeInterval(3600))
                Task { await vm.snoozeReminder(id, until: until) }
            }
            .buttonStyle(.kitSecondary)
            .disabled(busy)
        }
    }

    // MARK: - A thread row (P3b)

    @ViewBuilder
    private func threadButtons(_ facts: RefFacts) -> some View {
        let model = InboxRefRowModel(facts: facts, platform: .mac, grants: Grants(permissions: true, typing: true))
        let busy = vm.isWritingEntry(entry.id)
        let replies = facts.kind == .inboxItem && model.canReply && !facts.replyWaiting
        if replies {
            Button("Reply…") {
                // The composer opens at once, in the card the row stands for.
                vm.startReply(Int(facts.id))
                Task { await vm.selectListEntry(entry.id, byOwner: true) }
            }
            .buttonStyle(.kitPrimary)
        }
        let presses = InboxRowActions.threadPresses(model)
        ForEach(Array(presses.enumerated()), id: \.element.label) { index, press in
            threadButton(press, prominent: !replies && index == 0).disabled(busy)
        }
    }

    @ViewBuilder
    private func threadButton(_ press: InboxRowActions.ThreadPress, prominent: Bool) -> some View {
        let action = { Task { await vm.pressThread(entry.id, verb: press.verb) } }
        if press.verb == .dismiss {
            InboxDismissButton { _ = action() }
        } else if prominent {
            Button(press.label) { _ = action() }.buttonStyle(.kitPrimary)
        } else {
            Button(press.label) { _ = action() }.buttonStyle(.kitSecondary)
        }
    }

    private func refFacts(_ card: Card?) -> RefFacts? {
        guard let card, let key = entry.refKey else { return nil }
        return card.refFacts.first { InboxRefRowModel.key($0) == key }
    }
}

/// The mockup's grey Dismiss: quiet text in the secondary colour.
struct InboxDismissButton: View {
    let action: () -> Void

    var body: some View {
        Button(InboxRowActions.dismissStep, action: action)
            .buttonStyle(.kitQuiet)
            .foregroundStyle(.secondary)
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

    /// The digest an inline or menu Approve pins: the displayed approval's
    /// `argsSHA256`, only while the row may decide (`canDecideInline`) and
    /// its native card offers Approve (`MacAgentActionCard.rowButtons`,
    /// STRIP-03: never a pending `save_automation`, which opens its draft,
    /// nor a Slack send still waiting for its workspace pick). Nil: no Approve.
    static func approveDigest(_ entry: InboxListEntry, card: Card, record: AgentAction?) -> String? {
        guard entry.canDecideInline, let record, let digest = card.approval?.argsSHA256, !digest.isEmpty,
              MacAgentActionCard.rowButtons(for: record, sessionHolds: false).contains(.approve) else { return nil }
        return digest
    }

    /// Discuss…: AI Chat with the card attached and its first message in the
    /// composer, not sent.
    static func discuss(_ card: Card, entry: InboxListEntry) -> InboxCardCommand {
        // An approval discusses its proposal; any other card its output, even with an action ref.
        let isApproval = card.approval != nil || card.cardKind == .approvalNative
        let selection: InboxSelection = (isApproval ? actionID(card).map(InboxSelection.proposal) : nil)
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
