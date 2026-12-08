import ChatUI
import ChatWire
import SwiftUI
import WatchtowerCore

/// One proposal of the Tune chat as its compact card shows it (mockup §4):
/// the kind line ("Automation · Morning brief", "Folder · “Release acme
/// 2.0”"), what it changes, the model's reason, and the presses its status
/// allows. Built from the row the conversation's `agent_actions` hold; the
/// args are the ones Go pinned at propose time, never re-derived.
struct InboxTuningCard: Identifiable {
    /// The Tune chat's own tools (Go `tools.InboxTuningOwnTools`): only their proposals draw this card. Every other
    /// proposal on the chat — a tool it shares with the main chat since chat workbench parity (spec 2026-12-03 §1) —
    /// draws the shared `MacAgentActionCard` (the Confluence diff, the Slack workspace picker, the patched approve).
    static let ownTools: Set<String> = [
        "inbox_overview", "inbox_presses", "list_automations", "get_automation", "list_automation_runs",
        "list_inbox_folders", "draft_automation", "save_automation", "propose_inbox_route"
    ]

    /// Whether `tool`'s proposal draws this card (one of `ownTools`) rather than the shared one.
    static func drawsOwnCard(_ tool: String) -> Bool { ownTools.contains(tool) }

    enum Press: Equatable {
        case accept, openDraft, decline, retry, dismiss
    }

    /// Where the row stands, as the card says it.
    enum State: Equatable {
        /// Pending: the owner decides.
        case open
        /// Approved or executing: the change is being applied.
        case working(String)
        /// Applied, rejected or a dismissed failure.
        case settled(String, applied: Bool)
        /// Failed and not dismissed: the error, and the shared card's offer
        /// (`AgentActionCard.settledOffer`): Retry where the tool may run
        /// again, Dismiss for a NoRetry tool.
        case failed(String)
        /// Deleted before the owner decided.
        case gone
    }

    let id: Int64
    let kindLine: String
    let lines: [String]
    /// A recipe edit's changed lines ("− schedule: daily 08:00", "+ …"),
    /// `diffLimit` at most; empty for anything else.
    let diff: [String]
    let reason: String
    let state: State
    let presses: [Press]
    /// Beside Dismiss on a failed NoRetry row: ask Tune again.
    let note: String?

    init(_ action: AgentAction) {
        self.init(action, gone: false)
    }

    static func gone(_ action: AgentAction) -> Self { Self(action, gone: true) }

    private init(_ action: AgentAction, gone: Bool) {
        id = action.id
        reason = action.reason
        let isSave = action.tool == SaveAutomationCardModel.tool
        var applied = ""
        var diff: [String] = []
        if isSave {
            let model = SaveAutomationCardModel(action: action)
            kindLine = InboxTuningTexts.automationKind(Self.automationName(action.argsJSON))
            diff = Self.changedLines(model.diff)
            lines = diff.isEmpty ? ["When: " + model.whenLine] : []
            applied = model.appliedNote
        } else if let route = RouteArgs(action.argsJSON) {
            // The folder and the move in the shared card's words, each title quoted.
            let summary = MacAgentActionCard.summaryLines(for: action)
            kindLine = summary.first ?? ""
            // Zero past cards says so outright, as the snapshot it is.
            lines = route.pastCards == 0
                ? [InboxTuningTexts.moveWithoutPastCards(automation: route.automation)]
                : Array(summary.dropFirst().prefix(1))
            applied = InboxTuningTexts.moved(automation: route.automation, path: route.path)
        } else {
            kindLine = MacAgentActionCard.title(for: action)
            lines = MacAgentActionCard.summaryLines(for: action)
            applied = "Applied"
        }
        self.diff = diff
        if gone {
            state = .gone
        } else {
            switch action.status {
            case "pending": state = .open
            case "approved", "executing": state = .working(isSave ? InboxTuningTexts.saving : InboxTuningTexts.moving)
            case "applied": state = .settled(applied, applied: true)
            case "failed" where !action.dismissedAt.isEmpty: state = .settled(InboxTuningTexts.dismissed, applied: false)
            case "failed": state = .failed(action.error.isEmpty ? "It failed." : action.error)
            default: state = .settled(InboxTuningTexts.declined, applied: false)
            }
        }
        var note: String?
        switch state {
        // A pending save is read and saved in the editor (STRIP-01/03): Open
        // Draft, as the Inbox's own save pane and the phone offer.
        case .open: presses = isSave ? [.openDraft, .decline] : [.accept, .decline]
        case .failed:
            switch ChatUI.AgentActionCard.settledOffer(for: action) {
            case .retry: presses = [.retry]
            case .dismiss:
                presses = [.dismiss]
                note = ChatUI.AgentActionCard.dismissNote(for: action)
            case .none: presses = []
            }
        case .working, .settled, .gone: presses = []
        }
        self.note = note
    }

    var isFailed: Bool {
        if case .failed = state { return true }
        return false
    }

    /// How many changed lines the compact card shows; the draft shows all.
    static let diffLimit = 6

    /// An edit's added and removed lines, marked; the rest is counted.
    private static func changedLines(_ diff: OwnerAskSnapshotDiff?) -> [String] {
        let changed: [String] = diff?.lines.compactMap { line in
            switch line {
            case .same: nil
            case let .added(text): "+ \(text)"
            case let .removed(text): "− \(text)"
            }
        } ?? []
        guard changed.count > diffLimit else { return changed }
        return Array(changed.prefix(diffLimit)) + ["… \(changed.count - diffLimit) more changed lines"]
    }

    /// The recipe's name, else its slug.
    private static func automationName(_ args: String) -> String {
        let object = (try? JSONSerialization.jsonObject(with: Data(args.utf8))) as? [String: Any]
        let name = (object?["name"] as? String) ?? ""
        return name.isEmpty ? (object?["slug"] as? String) ?? "" : name
    }

    /// What the applied line of a `propose_inbox_route` needs from its stored
    /// args (`internal/inboxtune/tools_route.go` `routeArgs`).
    private struct RouteArgs {
        let automation: String
        let path: [String]
        let pastCards: Int

        init?(_ json: String) {
            guard let object = (try? JSONSerialization.jsonObject(with: Data(json.utf8))) as? [String: Any],
                  let folder = object["folder_title"] as? String else { return nil }
            automation = object["automation_name"] as? String ?? ""
            let path = object["folder_path"] as? [String] ?? []
            self.path = path.isEmpty ? [folder] : path
            pastCards = (object["past_cards"] as? NSNumber)?.intValue ?? 0
        }
    }
}

/// The compact proposal card of the Tune panel (mockup §4's `.prop`).
struct InboxTuningProposalCard: View {
    let card: InboxTuningCard
    /// A decision of this row is under way.
    let inFlight: Bool
    /// Why the last decision of this row failed (`AgentActionFeed.rowErrors`).
    let error: String?
    let onPress: (InboxTuningCard.Press) -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.compact) {
            Text(card.kindLine)
                .font(.caption.weight(.semibold))
                .foregroundStyle(.secondary)
            ForEach(card.lines, id: \.self) { line in
                Text(line)
                    .font(.callout)
                    .fixedSize(horizontal: false, vertical: true)
                    .textSelection(.enabled)
            }
            if !card.diff.isEmpty {
                VStack(alignment: .leading, spacing: 0) {
                    ForEach(Array(card.diff.enumerated()), id: \.offset) { _, line in
                        Text(line)
                            .font(.caption.monospaced())
                            .foregroundStyle(line.hasPrefix("+") ? .primary : .secondary)
                            .lineLimit(1)
                            .truncationMode(.tail)
                    }
                }
                .textSelection(.enabled)
            }
            if !card.reason.isEmpty, card.state == .open {
                Text(card.reason)
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
            stateLine
            // A refusal belongs to a row still waiting on the owner; once it
            // settled elsewhere its outcome says what happened.
            if let error, card.state == .open || card.isFailed {
                Text(error)
                    .font(.caption)
                    .foregroundStyle(Tone.status("red"))
                    .fixedSize(horizontal: false, vertical: true)
                    .textSelection(.enabled)
            }
            if !card.presses.isEmpty {
                HStack(spacing: Spacing.regular) {
                    ForEach(card.presses, id: \.self) { press in
                        button(press)
                    }
                }
                .controlSize(.small)
                .disabled(inFlight)
                .padding(.top, Spacing.small)
            }
            if let note = card.note {
                Text(note).font(.caption).foregroundStyle(.secondary)
            }
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
        .accessibilityIdentifier("inboxTune.proposal.\(card.id)")
    }

    @ViewBuilder private var stateLine: some View {
        switch card.state {
        case .open:
            EmptyView()
        case let .working(text):
            HStack(spacing: Spacing.compact) {
                ProgressView().controlSize(.small)
                Text(text).font(.caption).foregroundStyle(.secondary)
            }
        case let .settled(text, applied):
            Label(text, systemImage: applied ? "checkmark.circle.fill" : "minus.circle")
                .font(.caption)
                .foregroundStyle(applied ? Tone.success : .secondary)
        case let .failed(text):
            Label(text, systemImage: "exclamationmark.triangle")
                .font(.caption)
                .foregroundStyle(Tone.warning)
                .fixedSize(horizontal: false, vertical: true)
        case .gone:
            Text(InboxTuningTexts.gone).font(.caption).foregroundStyle(.secondary)
        }
    }

    @ViewBuilder private func button(_ press: InboxTuningCard.Press) -> some View {
        switch press {
        case .accept:
            // Secondary, as the Analytics panel's Accept (its D17): several
            // cards share the panel, and a screen has one prominent action.
            Button(InboxTuningTexts.accept) { onPress(.accept) }.buttonStyle(.kitSecondary)
        case .openDraft:
            // Secondary, like Accept: the panel may hold several save cards,
            // and a screen has one prominent action (style guide).
            Button(InboxTuningTexts.openDraft) { onPress(.openDraft) }.buttonStyle(.kitSecondary)
        case .decline:
            Button(InboxTuningTexts.decline) { onPress(.decline) }.buttonStyle(.kitSecondary)
        case .retry:
            Button(InboxTuningTexts.retry) { onPress(.retry) }.buttonStyle(.kitSecondary)
        case .dismiss:
            Button(InboxTuningTexts.dismiss) { onPress(.dismiss) }.buttonStyle(.kitSecondary)
        }
    }
}
