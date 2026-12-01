import SwiftUI
import WatchtowerCore

/// One proposal of the Tune chat as its compact card shows it (mockup §4):
/// the kind line ("Automation · Morning brief", "Folder · Release acme
/// 2.0"), what it changes, the model's reason, and the presses its status
/// allows. Built from the row the conversation's `agent_actions` hold; the
/// args are the ones Go pinned at propose time, never re-derived.
struct InboxTuningCard: Identifiable {
    enum Press: Equatable {
        case accept, edit, decline, dismiss
    }

    /// Where the row stands, as the card says it.
    enum State: Equatable {
        /// Pending: the owner decides.
        case open
        /// Approved or executing: the change is being applied.
        case working(String)
        /// Applied, rejected or a dismissed failure.
        case settled(String, applied: Bool)
        /// Failed and not dismissed: the error, and Dismiss.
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
            kindLine = InboxTuningTexts.folderKind(route.path, isNew: route.isNew)
            lines = [InboxTuningTexts.moveLine(automation: route.automation, pastCards: route.pastCards)]
            applied = InboxTuningTexts.moved(automation: route.automation, folder: route.folder)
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
        switch state {
        case .open: presses = isSave ? [.accept, .edit, .decline] : [.accept, .decline]
        case .failed: presses = [.dismiss]
        case .working, .settled, .gone: presses = []
        }
    }

    /// How many changed lines the compact card shows; the review shows all.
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

    /// `propose_inbox_route`'s stored args (`internal/inboxtune/tools_route.go` `routeArgs`).
    private struct RouteArgs {
        let automation: String
        let folder: String
        let path: [String]
        let pastCards: Int
        let isNew: Bool

        init?(_ json: String) {
            guard let object = (try? JSONSerialization.jsonObject(with: Data(json.utf8))) as? [String: Any],
                  let folder = object["folder_title"] as? String else { return nil }
            automation = object["automation_name"] as? String ?? ""
            self.folder = folder
            let path = object["folder_path"] as? [String] ?? []
            self.path = path.isEmpty ? [folder] : path
            pastCards = (object["past_cards"] as? NSNumber)?.intValue ?? 0
            isNew = !((object["new_folder_title"] as? String) ?? "").isEmpty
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
            if let error {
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
        case .edit:
            Button(InboxTuningTexts.edit) { onPress(.edit) }.buttonStyle(.kitSecondary)
        case .decline:
            Button(InboxTuningTexts.decline) { onPress(.decline) }.buttonStyle(.kitSecondary)
        case .dismiss:
            Button(InboxTuningTexts.dismiss) { onPress(.dismiss) }.buttonStyle(.kitSecondary)
        }
    }
}
