import ChatUI
import ChatWire
import SwiftUI
import WatchtowerDesign
import WatchtowerInterface

/// A Needs approval entry: a proposal (`a…`) is `ChatUI`'s shared approval card in the phone's style, the same card
/// the phone chat draws (mobile Inbox spec §12, asks #1469 and #1409), wired to the Inbox's presses; a due reminder
/// keeps its own card (`InboxReminderCard`).
struct InboxApprovalCard: View {
    let center: InboxCenter
    let card: InboxCardModel
    let grants: Grants
    let now: Date
    var hubAway = false
    var hubName = ""
    var host: TowerHost = .mac
    var builtinAlways = false
    var timeZone: TimeZone = .current

    /// The card as the tab draws it: the hub away (Waiting to send), its name and kind from the tab's inputs.
    init(center: InboxCenter, card: InboxCardModel, inputs: InboxInputs) {
        self.init(center: center, card: card, grants: inputs.grants, now: inputs.now, hubAway: inputs.macAway != nil,
                  hubName: inputs.hubName, host: inputs.host, builtinAlways: inputs.builtinAlways)
    }

    init(
        center: InboxCenter,
        card: InboxCardModel,
        grants: Grants,
        now: Date,
        hubAway: Bool = false,
        hubName: String = "",
        host: TowerHost = .mac,
        builtinAlways: Bool = false,
        timeZone: TimeZone = .current
    ) {
        self.builtinAlways = builtinAlways
        self.center = center
        self.card = card
        self.grants = grants
        self.now = now
        self.hubAway = hubAway
        self.hubName = hubName
        self.host = host
        self.timeZone = timeZone
    }

    var body: some View {
        if card.card.cardKind == .reminder {
            InboxReminderCard(center: center, card: card, now: now, timeZone: timeZone)
        } else {
            VStack(alignment: .leading, spacing: Spacing.regular) {
                AgentActionCard(
                    action: ChatAgentAction(inboxCard: card.card),
                    services: Self.services(center: center, card: card.card, grants: grants, hubAway: hubAway, hubName: hubName,
                                            now: now, host: host, builtinAlways: builtinAlways),
                    contextLabel: card.sourceLine.isEmpty ? nil : card.sourceLine,
                    offersRetry: card.card.approval?.superseded != true
                )
                .environment(\.chatUIStyle, PhoneChatStyle())
                .environment(\.chatHostText, .phone(hubName))
                // Didn't confirm (the card's own line) is left only by reading the Inbox again; nothing is re-sent.
                if Self.offersRefresh(center: center, card: card.card) {
                    Button(InboxText.refresh) { Task { await center.refresh(rows: Self.refreshRows(card.card)) } }
                        .buttonStyle(PhoneArtifactButtonStyle(primary: false))
                }
            }
        }
    }

    /// The row a decision's press state lives on: the proposal `a<id>` the act names (a recipe's artifact is drawn
    /// as `o<id>`), else the card's id.
    static func pressRow(_ card: InboxCard) -> String {
        InboxApprovalModel.target(of: card) ?? card.id
    }

    /// The rows the decision's Refresh forgets: its proposal's alone, never another row's Didn't confirm.
    static func refreshRows(_ card: InboxCard) -> [String] {
        InboxApprovalModel.target(of: card).map { [$0] } ?? []
    }

    /// Refresh under a decision whose press the hub could not confirm. None on a card with no decision target (an
    /// older tower's recipe card): nothing but Run now is pressed there, and its banner carries the Refresh.
    static func offersRefresh(center: InboxCenter, card: InboxCard) -> Bool {
        guard let target = InboxApprovalModel.target(of: card) else { return false }
        return center.rowState(target) == .unknown
    }

    /// The shared card's services on a Needs approval entry (§12.3): Approve (pinned to the digest drawn) and Reject,
    /// Retry and Dismiss as `inbox.act` `approval` presses through the center; a Not delivered press's named Retry
    /// re-sends the same outbox action. Approve, Retry and Dismiss need `permissions`; without it the card shows the
    /// notes (`InboxApprovalState`) and these send nothing. Edit… stays on the Mac (no edits here).
    static func services(
        center: InboxCenter,
        card: InboxCard,
        grants: Grants,
        hubAway: Bool,
        hubName: String,
        now: Date,
        host: TowerHost = .mac,
        builtinAlways: Bool = false
    ) -> ChatApprovalServices {
        let model = InboxApprovalModel(card: card, platform: .phone, grants: grants, now: now)
        let send: (ApprovalVerb, Bool) -> Void = { verb, always in
            // A recipe's card from an older tower names no proposal: the tower would refuse it.
            guard let probe = model.request(verb, requestID: "", always: always) else { return }
            Task { await center.press { ActRequest(requestID: $0, target: probe.target, verb: probe.verb, params: probe.params) } }
        }
        let press: (ApprovalVerb) -> Void = { send($0, false) }
        let row = pressRow(card)
        let targetRow = model.targetRow
        // Without a proposal to name nothing is offered as live: no Retry, Dismiss or Try again (the state's note
        // says to update the tower instead).
        let decidable = model.target != nil
        return ChatApprovalServices(
            decide: { _, answer in
                switch answer {
                case .approve(nil): if model.canApprove { press(.approve) }
                case .reject: if model.canReject { press(.reject) }
                // No edits on the phone: an edited approve is never sent as a plain one, nor a browser card's answer
                // (that card offers Deny alone here).
                case .approve(_?), .answer: break
                }
            },
            state: { _ in
                InboxApprovalState.make(card: card, rowState: center.rowState(row), grants: grants, hubAway: hubAway,
                                        hubName: hubName, now: now, host: host)
            },
            // A chat's built-in call: Allow always is `inbox.act` approve with `always` (#2595), only to a hub that takes it.
            approveAlways: builtinAlways && card.approval?.tool == BuiltinCallProposal.tool
                ? { _ in if model.canApprove { send(.approve, true) } } : nil,
            retry: decidable ? { _ in if InboxApprovalState.mayRetry(card, grants: grants) { press(.retry) } } : nil,
            dismiss: decidable ? { _ in if grants.permissions { press(.dismiss) } } : nil,
            sessionHoldsCall: InboxApprovalState.sessionHolds,
            title: { _ in InboxApprovalState.title(card) },
            details: { _ in
                InboxApprovalState.summary(card).map {
                    AnyView(Text($0).font(.callout).lineLimit(3).fixedSize(horizontal: false, vertical: true))
                }
            },
            decisionOverride: { _ in
                decidable ? InboxTargetRow.view(targetRow, canRetry: grants.permissions, host: host) { press(.retry) } : nil
            },
            resend: { _ in
                if case let .refused(_, retry)? = center.rowState(row) {
                    Task { await center.retry(retry) }
                }
            }
        )
    }
}

/// What an Inbox target button's proposal draws in place of the decision row (`InboxApprovalModel.targetRow`, the
/// Mac's `MacAgentActionCard.targetRowView`): stuck offers "Didn't finish" with Try again; creating shows progress;
/// anything else keeps the card's row (nil).
enum InboxTargetRow {
    static func view(
        _ row: InboxApprovalModel.TargetRow, canRetry: Bool, host: TowerHost = .mac, onTryAgain: @escaping () -> Void
    ) -> AnyView? {
        switch row {
        case .decision:
            return nil
        case .inFlight:
            return AnyView(ProgressView().controlSize(.small))
        case .stuck:
            return AnyView(InboxStuckTargetRow(canRetry: canRetry, host: host, onTryAgain: onTryAgain))
        }
    }
}

private struct InboxStuckTargetRow: View {
    let canRetry: Bool
    let host: TowerHost
    let onTryAgain: () -> Void
    @Environment(\.chatUIStyle) private var style

    var body: some View {
        HStack(spacing: Spacing.regular) {
            Text(InboxText.didntFinish).font(.caption).foregroundStyle(.secondary)
            if canRetry {
                style.approvalButton(InboxText.tryAgain, prominent: true, action: onTryAgain)
            } else {
                Text(ChatText.retryElsewhere(host)).font(.caption).foregroundStyle(.secondary)
            }
        }
    }
}

/// A due reminder in Needs approval: its time, its note, the message it is about, and Done and Snooze 1h through the
/// reminder ref's own presses.
struct InboxReminderCard: View {
    let center: InboxCenter
    let card: InboxCardModel
    let now: Date
    var timeZone: TimeZone = .current
    @Environment(\.openURL) private var openURL

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.compact) {
            Text(title).font(TypeScale.rowEmphasis)
            if !card.preview.isEmpty {
                Text(card.preview).font(TypeScale.rowTitle).lineLimit(3)
            }
            if let url = PhoneArtifactLayout.webURL(card.card.link) {
                Button(InboxPhoneText.openInDetail(InboxPhoneText.messageLink)) { openURL(url) }
                    .font(TypeScale.meta)
                    .foregroundStyle(PhoneTone.accent.color)
            }
            if let row = card.refRows.first {
                reminderButtons(row).padding(.top, Spacing.compact)
            }
        }
        .card(.waiting)
    }

    private var title: String {
        guard let at = InboxCardRowModel.date(card.card.stamp) else { return card.title }
        return InboxText.reminderLine(at: at, timeZone: timeZone)
    }

    /// The reminder's press was not delivered or could not be confirmed: its recovery (`PhoneRefRowActions.retry`)
    /// is its one button.
    static func offersOnlyItsRecovery(_ state: InboxRowState?) -> Bool {
        state == .unknown || state?.isUndelivered == true
    }

    private func reminderButtons(_ row: InboxRefRowModel) -> some View {
        let actions = InboxRefRowActions(center: center, card: card, now: now, onReply: { _ in }, openURL: { openURL($0) })
        let drawn = actions(ArtifactRef(kind: .reminder, id: row.facts.id))
        return VStack(alignment: .leading, spacing: Spacing.compact) {
            if let error = drawn.error {
                Text(error).font(TypeScale.meta).foregroundStyle(PhoneTone.red.color)
            }
            FlowRow(spacing: Spacing.regular, lineSpacing: Spacing.regular) {
                if Self.offersOnlyItsRecovery(center.rowState(row.key)), let retry = drawn.retry {
                    // Not delivered: its named Retry; unconfirmed: its Refresh — the reminder's one action, Done and
                    // Snooze would send nothing.
                    Button(retry.title, action: retry.action).buttonStyle(PhoneArtifactButtonStyle(primary: true))
                } else {
                    ForEach(Array(row.menu.enumerated()), id: \.offset) { offset, verb in
                        Button(InboxRefVerbs.title(verb, kind: row.facts.kind)) { actions.press(verb, row) }
                            .buttonStyle(PhoneArtifactButtonStyle(primary: offset == 0))
                    }
                }
            }
        }
    }
}
