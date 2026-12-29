import ChatWire
import SwiftUI
import WatchtowerDesign

/// An answered agent action inside a reply's "Worked" list (spec 2026-12-06-chat-compact-action-cards goals 2, 3, 6):
/// one line — the outcome's icon, the action's headline (`ActionHeadline`), its short closed state — cut at its tail. A
/// click shows the card's body under it (`AgentActionCard` in `.details`: the call whole, folder, fields, diff, links,
/// error, rule line, and a settled card's Retry or Dismiss; no header, no pending buttons). A failed or interrupted
/// action starts open. The same on the Mac and the iPhone; the status tone comes from `ChatUIStyle`.
struct ActionRow: View {
    let action: ChatAgentAction
    let services: ChatApprovalServices
    /// The engine's title, for a tool the catalog does not know (the part's, as the card's `fallbackTitle`).
    var fallbackTitle: String?
    // Tri-state by design: nil follows `startsExpanded` until the owner clicks.
    @State private var expanded: Bool? // swiftlint:disable:this discouraged_optional_boolean
    @Environment(\.chatUIStyle) private var style

    var body: some View {
        let proposal = BuiltinCallProposal(action: action)
        let open = expanded ?? Self.startsExpanded(action, proposal: proposal)
        let kind = Self.kind(for: action, proposal: proposal)
        let tone = style.approvalRowTone(kind)
        let headline = headline(proposal)
        let toggle = { expanded = !open }
        VStack(alignment: .leading, spacing: Spacing.small) {
            Button(action: toggle) {
                HStack(alignment: .firstTextBaseline, spacing: Spacing.compact) {
                    Image(systemName: AgentActionCard.lineIcon(for: action) ?? Self.icon(kind)).foregroundStyle(tone).font(.caption)
                    Text(headline)
                        .font(.caption)
                        .foregroundStyle(Color.primary)
                        .lineLimit(1)
                        .truncationMode(.tail)
                        .chatPressTarget(headline, id: "action:\(action.id)", tap: toggle)
                    if action.external {
                        // The card header's mark: this action writes outside Watchtower.
                        Image(systemName: "arrow.up.right.square")
                            .font(.caption2)
                            .foregroundStyle(.secondary)
                            .accessibilityLabel(Self.externalLabel)
                    }
                    Spacer(minLength: Spacing.regular)
                    Text(Self.status(for: action, proposal: proposal, sessionHolds: services.sessionHoldsCall?(action) ?? false))
                        .font(.caption)
                        .foregroundStyle(tone)
                        .accessibilityIdentifier("chat.actionRow.status")
                    Image(systemName: open ? "chevron.down" : "chevron.right")
                        .font(.caption2)
                        .foregroundStyle(.tertiary)
                }
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .accessibilityIdentifier("chat.actionRow.\(action.id)")
            if open {
                AgentActionCard(action: action, services: services, fallbackTitle: fallbackTitle, drafts: nil,
                                presentation: .details)
                    .padding(.leading, Spacing.large)
            }
        }
    }

    private func headline(_ proposal: BuiltinCallProposal?) -> String {
        let title = services.title?(action) ?? AgentActionCard.cardTitle(for: action, fallback: fallbackTitle)
        return ActionHeadline.headline(for: action, proposal: proposal, title: title)
    }

    static let externalLabel = "Writes outside Watchtower"

    /// A failed or interrupted action starts open: its error matters (goal 6).
    static func startsExpanded(_ action: ChatAgentAction, proposal: BuiltinCallProposal?) -> Bool {
        ActionHeadline.isFailure(action, proposal: proposal)
    }

    /// The row's short closed state: a built-in call's ("Allowed", "Denied", "Expired"…, "Failed" when it ran and
    /// failed), every other action's card status ("Done", "Rejected", "Failed").
    static func status(for action: ChatAgentAction, proposal: BuiltinCallProposal?, sessionHolds: Bool) -> String {
        guard action.tool == BuiltinCallProposal.tool else {
            return AgentActionCard.statusLabel(for: action, sessionHolds: sessionHolds)
        }
        let state = BuiltinCallProposal.state(of: action, proposal: proposal)
        // Allowed, then it ran and failed: "Failed", whether or not the owner dismissed it since.
        let ranAndFailed = switch state {
        case .allowed, .allowedAlways, .allowedOnce: action.status == "failed"
        default: false
        }
        return ranAndFailed ? AgentActionCard.statusLabel(for: action, sessionHolds: sessionHolds)
            : BuiltinCallProposal.statusLabel(state)
    }

    /// The row's tone: done, failed, or neither (denied, rejected, expired, stopped).
    static func kind(for action: ChatAgentAction, proposal: BuiltinCallProposal?) -> ChatApprovalHeader.Kind {
        if action.status == "failed" {
            // A failure that matters is red; one that never ran, or that the owner dismissed, is neither.
            return ActionHeadline.isFailure(action, proposal: proposal) ? .failed : .neutral
        }
        if action.status == "applied" { return AgentActionCard.headerKind(for: action) }
        guard action.tool == BuiltinCallProposal.tool else { return .neutral }
        return AgentActionCard.builtinHeaderKind(BuiltinCallProposal.state(of: action, proposal: proposal))
    }

    /// The step lines' icons: done, failed, and a stopped mark for the rest.
    static func icon(_ kind: ChatApprovalHeader.Kind) -> String {
        switch kind {
        case .done: "checkmark.circle"
        case .failed: "xmark.octagon"
        case .waiting, .neutral: "stop.circle"
        }
    }
}
