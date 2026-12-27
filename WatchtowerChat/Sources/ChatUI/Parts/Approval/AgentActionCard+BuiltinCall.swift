import ChatWire
import SwiftUI
import WatchtowerDesign

/// A chat's built-in call (`builtin_tool_call`, #2595) on the shared card, the same on the Mac and the iPhone
/// (mockups §1–§5 of `docs/design/mockups/chat-workbench-parity/`): the kind's title ("Run a command"), the call whole —
/// the command or path, an edit's "(+3 −1)" with **Show diff ▸**, every other input key labelled, the folder it runs
/// in — and **Deny**, **Allow always “…”** (only where the card offers a rule and the screen can save one) and
/// **Allow**. Once answered the card closes to one line ("Allowed · git log --oneline -5", "Expired — no answer in
/// 15 min", "Allowed once — the rule was not saved: …"). Allow and Allow always pin the digest of the args shown
/// (AGENT-07); args that reached this device clipped offer no Allow and say where to answer instead.
extension AgentActionCard {
    /// A pending card's decision buttons, in the Mac's order (the phone stacks them Allow first).
    public enum BuiltinButton: Equatable {
        case deny
        /// Allow always, with its exact label from Go.
        case allowAlways(String)
        case allow
    }

    /// The buttons a pending built-in card offers: Deny always; Allow when the call reached this device readable and
    /// with a digest to pin; Allow always besides when its card offers a rule and the screen can save one
    /// (`ChatApprovalServices.approveAlways`).
    public static func builtinButtons(
        for action: ChatAgentAction, proposal: BuiltinCallProposal?, canAlways: Bool
    ) -> [BuiltinButton] {
        guard action.isPending else { return [] }
        guard let proposal, action.approveDigest != nil else { return [.deny] }
        if canAlways, let label = proposal.alwaysLabel { return [.deny, .allowAlways(label), .allow] }
        return [.deny, .allow]
    }

    /// One line of a built-in card's body, in order.
    public struct BuiltinLine: Hashable {
        public enum Kind: Hashable {
            /// The command, monospaced.
            case code
            /// A path, a url, a skill's name, a closed card's line.
            case plain
            /// "(+3 −1)" with Show diff ▸ beside it.
            case diffStat
            /// The unified diff, monospaced, scrollable.
            case diff
            /// A labelled value ("Pattern: *.swift").
            case field(String)
            /// The folder, the compound line, the gate's reason, the clip note.
            case secondary
            /// The credentials line, the Skill's warning.
            case warning
        }

        public let kind: Kind
        public let text: String

        public init(_ kind: Kind, _ text: String) {
            self.kind = kind
            self.text = text
        }
    }

    /// The body of a built-in card: the call while it waits, the one closed line once answered, or — args clipped on
    /// the way — the headline the clip left and where to answer instead. In a feed action row's details (`.details`) a
    /// settled call shows the whole call, then how it closed (unless that only repeats "Allowed · <call>") and its rule
    /// line. Outside the feed (`.standard`) the call's description is one of its fields; in the feed it is the headline.
    public static func builtinLines(
        for action: ChatAgentAction,
        proposal: BuiltinCallProposal?,
        diffShown: Bool,
        cutNote: String,
        home: String? = BuiltinCallProposal.localHome,
        outcome: BuiltinCallProposal.RuleOutcome? = nil,
        presentation: Presentation = .standard
    ) -> [BuiltinLine] {
        let outcome = outcome ?? BuiltinCallProposal.ruleOutcome(of: action)
        let state = BuiltinCallProposal.state(of: action, proposal: proposal, outcome: outcome)
        if state != .pending,
           let closed = BuiltinCallProposal.closedLine(state, proposal: proposal, action: action, outcome: outcome) {
            let rule = BuiltinCallProposal.ruleLine(state, proposal: proposal, action: action, outcome: outcome)
            let ruleLines = rule.map { [BuiltinLine(.secondary, $0)] } ?? []
            guard presentation == .details, let proposal else { return [BuiltinLine(.plain, closed)] + ruleLines }
            let closedLines = state == .allowed ? [] : [BuiltinLine(.secondary, closed)]
            return callLines(proposal, diffShown: diffShown, home: home, presentation: presentation, settled: true)
                + closedLines + ruleLines
        }
        guard let proposal else {
            return [BuiltinLine(.plain, BuiltinCallProposal.clippedHeadline(action.argsJSON) ?? "Built-in call"),
                    BuiltinLine(.secondary, cutNote)]
        }
        return callLines(proposal, diffShown: diffShown, home: home, presentation: presentation, settled: false)
    }

    /// The call whole: its summary, diff, fields, the folder, and the lines about its rule. A settled call drops the
    /// lines that only explain why Allow always is not offered; the credentials warning always stays.
    private static func callLines(
        _ proposal: BuiltinCallProposal, diffShown: Bool, home: String?, presentation: Presentation, settled: Bool
    ) -> [BuiltinLine] {
        var lines: [BuiltinLine] = []
        if proposal.showsSummary { lines.append(BuiltinLine(proposal.summaryIsCode ? .code : .plain, proposal.summary)) }
        if let diff = proposal.diff {
            lines.append(BuiltinLine(.diffStat, diff.stat))
            if diffShown { lines.append(BuiltinLine(.diff, diff.unified)) }
        }
        lines += fields(of: proposal, presentation: presentation).map { BuiltinLine(.field($0.label), $0.value) }
        if proposal.kind == .skill { lines.append(BuiltinLine(.warning, BuiltinCallProposal.skillWarning)) }
        if let cwd = proposal.cwdLine(home: home) { lines.append(BuiltinLine(.secondary, cwd)) }
        if !settled, let askedBy = proposal.askedByLine { lines.append(BuiltinLine(.secondary, askedBy)) }
        if proposal.touchesCredentials {
            lines.append(BuiltinLine(.warning, BuiltinCallProposal.credentialsLine))
        } else if settled {
            return lines
        } else if proposal.isCompound {
            lines.append(BuiltinLine(.secondary, BuiltinCallProposal.compoundLine))
        } else if proposal.alwaysLabel == nil, !proposal.gateReason.isEmpty {
            // Why no Allow always: the gate's own words (a path outside the chat's folders).
            lines.append(BuiltinLine(.secondary, proposal.gateReason))
        }
        return lines
    }

    /// The labelled values the body lists, the description among them in its sorted place — except on the feed's card
    /// whose headline already says the whole description (one line). A row's details always list it: the row's
    /// one-line headline may cut it.
    private static func fields(of proposal: BuiltinCallProposal, presentation: Presentation) -> [BuiltinCallProposal.Field] {
        guard !proposal.description.isEmpty,
              presentation != .feed || !ActionHeadline.descriptionIsHeadline(proposal) else { return proposal.fields }
        var fields = proposal.fields
        let field = BuiltinCallProposal.Field(label: "description", value: proposal.description)
        fields.insert(field, at: fields.firstIndex { $0.label > field.label } ?? fields.endIndex)
        return fields
    }

    /// A call line (the command, a path, a closed line) longer than this many lines or characters is clipped to
    /// `showAllLineLimit` lines with **Show all ▸**; a shorter one is never clipped, so nothing Allow approves is cut
    /// without the toggle (AGENT-07).
    static let showAllLineLimit = 3
    static let showAllCharacterLimit = 240

    static func needsShowAll(_ text: String) -> Bool {
        text.count > showAllCharacterLimit || text.split(separator: "\n", omittingEmptySubsequences: false).count > showAllLineLimit
    }

    /// The card's title: the kind's ("Run a command"), or the clipped headline's tool's.
    public static func builtinTitle(for action: ChatAgentAction, proposal: BuiltinCallProposal?) -> String {
        if let proposal { return proposal.title }
        let tool = BuiltinCallProposal.clippedHeadline(action.argsJSON)?.split(separator: ":").first.map(String.init) ?? ""
        return tool.isEmpty ? "Built-in call" : BuiltinCallProposal(tool: tool, summary: "").title
    }

    /// The header's state: "waiting 0:42" while pending (the row's age; "Waiting" when the time is not known here),
    /// then the short closed state.
    static func builtinStatus(
        for action: ChatAgentAction,
        proposal: BuiltinCallProposal?,
        now: Date,
        state: BuiltinCallProposal.State? = nil
    ) -> String {
        let state = state ?? BuiltinCallProposal.state(of: action, proposal: proposal)
        if state == .pending { return BuiltinCallProposal.waitingLabel(createdAt: action.createdAt, now: now) }
        return BuiltinCallProposal.statusLabel(state)
    }

    static func builtinHeaderKind(_ state: BuiltinCallProposal.State) -> ChatApprovalHeader.Kind {
        switch state {
        case .pending: .waiting
        case .allowed, .allowedAlways, .allowedOnce: .done
        case .interrupted: .failed
        case .denied, .expired, .stopped: .neutral
        }
    }

    /// The row's error stays visible under the closed line unless the line already says it.
    static func builtinShowsError(
        _ action: ChatAgentAction,
        proposal: BuiltinCallProposal?,
        state: BuiltinCallProposal.State? = nil
    ) -> Bool {
        !action.error.isEmpty
            && !BuiltinCallProposal.closedLineCarriesError(state ?? BuiltinCallProposal.state(of: action, proposal: proposal))
    }

    /// A built-in card's header; a pending one with a known age counts it up each second. In the feed its title is the
    /// call's headline, the kind's title the label before it.
    @ViewBuilder
    func builtinHeader(_ proposal: BuiltinCallProposal?, state: BuiltinCallProposal.State) -> some View {
        let pressID = "approval:\(action.id)"
        let titles = Self.headerTitles(
            presentation: presentation, cardTitle: Self.builtinTitle(for: action, proposal: proposal),
            headline: ActionHeadline.headline(for: action, proposal: proposal)
        )
        if state == .pending, !action.createdAt.isEmpty {
            TimelineView(.periodic(from: .now, by: 1)) { context in
                style.approvalHeader(ChatApprovalHeader(
                    title: titles.title,
                    status: Self.builtinStatus(for: action, proposal: proposal, now: context.date, state: state),
                    external: false, kind: .waiting, label: titles.label
                ))
            }
            .chatPressTarget(titles.title, id: pressID)
        } else {
            style.approvalHeader(ChatApprovalHeader(
                title: titles.title, status: Self.builtinStatus(for: action, proposal: proposal, now: Date(), state: state),
                external: false, kind: Self.builtinHeaderKind(state), label: titles.label
            ))
            .chatPressTarget(titles.title, id: pressID)
        }
    }

    /// The pending card's buttons: Deny plain, Allow always plain, Allow the default; the phone stacks them.
    @ViewBuilder
    func builtinButtonRow(_ proposal: BuiltinCallProposal?) -> some View {
        let buttons = Self.builtinButtons(for: action, proposal: proposal, canAlways: services.approveAlways != nil)
        let deny = style.approvalButton(BuiltinCallProposal.denyLabel, prominent: false) { services.decide(action, .reject) }
            .accessibilityIdentifier("chat.approval.reject")
        let note = state?.approveNote
        if Self.builtinButtonsStacked {
            VStack(alignment: .leading, spacing: Spacing.regular) {
                if let note { approveNoteLine(note) } else { builtinAllowButtons(buttons) }
                deny
            }
        } else {
            HStack(spacing: Spacing.regular) {
                deny
                Spacer(minLength: Spacing.regular)
                if let note { approveNoteLine(note) } else { builtinAllowButtons(buttons) }
            }
        }
    }

    private func approveNoteLine(_ note: String) -> some View {
        Text(note).font(.caption).foregroundStyle(.secondary).accessibilityIdentifier("agentAction.approveNote")
    }

    /// Allow always then Allow on the Mac; Allow then Allow always on the phone.
    @ViewBuilder
    private func builtinAllowButtons(_ buttons: [BuiltinButton]) -> some View {
        let allow = buttons.contains(.allow)
        let always = buttons.lazy.compactMap { if case let .allowAlways(label) = $0 { label } else { nil } }.first
        if Self.builtinButtonsStacked, allow { builtinAllowButton }
        if let always, let approveAlways = services.approveAlways {
            style.approvalButton(Self.builtinAlwaysTitle(always, state: state), prominent: false) { approveAlways(action) }
                .accessibilityIdentifier("chat.approval.approveAlways")
        }
        if !Self.builtinButtonsStacked, allow { builtinAllowButton }
    }

    /// Allow always's title: after its own press failed, Retry with the rule it saves still named (the retry keeps
    /// the mode and the owner still sees the rule's scope); else its label.
    static func builtinAlwaysTitle(_ label: String, state: ChatApprovalState?) -> String {
        state?.approveFailedAlways == true ? "\(retryLabel) — \(label)" : label
    }

    /// Allow's title: Retry after a plain Allow failed; a failed Allow always leaves it Allow.
    static func builtinAllowTitle(state: ChatApprovalState?) -> String {
        state?.approveFailed == true && state?.approveFailedAlways != true ? retryLabel : BuiltinCallProposal.allowLabel
    }

    private var builtinAllowButton: some View {
        let title = Self.builtinAllowTitle(state: state)
        return style.approvalButton(title, prominent: true) { services.decide(action, .approve(patch: nil)) }
            .accessibilityIdentifier("chat.approval.approve")
    }
}

/// The body of a built-in card (`AgentActionCard.builtinLines`), with the diff behind **Show diff ▸**.
struct BuiltinCallDetails: View {
    let action: ChatAgentAction
    let proposal: BuiltinCallProposal?
    let cutNote: String
    let outcome: BuiltinCallProposal.RuleOutcome?
    var presentation: AgentActionCard.Presentation = .standard
    @State private var diffShown = false
    /// The clipped lines the owner opened with **Show all ▸**, by the line itself (its kind and text), so a line
    /// keeps its state whatever comes before it.
    @State private var shownWhole: Set<AgentActionCard.BuiltinLine> = []

    var body: some View {
        let lines = AgentActionCard.builtinLines(for: action, proposal: proposal, diffShown: diffShown, cutNote: cutNote,
                                                 outcome: outcome, presentation: presentation)
        VStack(alignment: .leading, spacing: Spacing.small) {
            ForEach(Array(lines.enumerated()), id: \.offset) { _, line in
                row(line)
            }
        }
    }

    @ViewBuilder
    private func row(_ line: AgentActionCard.BuiltinLine) -> some View {
        switch line.kind {
        case .code:
            clippable(line) {
                Text(line.text)
                    .font(.system(.callout, design: .monospaced))
                    .textSelection(.enabled)
            }
            .accessibilityIdentifier("agentAction.builtinSummary")
        case .plain:
            clippable(line) {
                Text(line.text).font(.callout).textSelection(.enabled)
            }
        case .diffStat:
            HStack(spacing: Spacing.regular) {
                Text(line.text).font(.caption.monospacedDigit()).foregroundStyle(.secondary)
                Button(diffShown ? BuiltinCallProposal.hideDiffLabel : BuiltinCallProposal.showDiffLabel) {
                    diffShown.toggle()
                }
                .approvalLinkStyle()
                .font(.caption)
                .accessibilityIdentifier("agentAction.builtinShowDiff")
            }
        case .diff:
            ScrollView {
                Text(line.text)
                    .font(.system(.caption, design: .monospaced))
                    .textSelection(.enabled)
                    .frame(maxWidth: .infinity, alignment: .leading)
            }
            .frame(maxHeight: Self.diffMaxHeight)
            .accessibilityIdentifier("agentAction.builtinDiff")
        case let .field(label):
            (Text("\(label): ").foregroundStyle(.secondary) + Text(line.text))
                .font(.caption)
                .textSelection(.enabled)
                .fixedSize(horizontal: false, vertical: true)
        case .secondary:
            Text(line.text).font(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
        case .warning:
            Label(line.text, systemImage: "exclamationmark.triangle.fill")
                .font(.caption)
                .foregroundStyle(.orange)
                .fixedSize(horizontal: false, vertical: true)
        }
    }

    /// A call line: whole when short; else clipped to three lines with **Show all ▸** / **Show less** under it.
    @ViewBuilder
    private func clippable<Content: View>(_ line: AgentActionCard.BuiltinLine, @ViewBuilder _ content: () -> Content) -> some View {
        let clip = Self.clip(line, shownWhole: shownWhole)
        if let clip {
            VStack(alignment: .leading, spacing: Spacing.small) {
                content()
                    .lineLimit(clip.lineLimit)
                    .fixedSize(horizontal: false, vertical: true)
                Button(clip.toggleLabel) { shownWhole = Self.toggling(line, in: shownWhole) }
                .approvalLinkStyle()
                .font(.caption)
                .accessibilityIdentifier("agentAction.builtinShowAll")
            }
        } else {
            content().fixedSize(horizontal: false, vertical: true)
        }
    }

    /// How a clipped line draws: its line limit and its toggle's label.
    struct Clip: Equatable {
        let lineLimit: Int?
        let toggleLabel: String
    }

    /// A long line's clip (nil: the line is short and always whole): three lines with **Show all ▸**, or whole with
    /// **Show less** once opened.
    static func clip(_ line: AgentActionCard.BuiltinLine, shownWhole: Set<AgentActionCard.BuiltinLine>) -> Clip? {
        guard AgentActionCard.needsShowAll(line.text) else { return nil }
        return shownWhole.contains(line) ? Clip(lineLimit: nil, toggleLabel: BuiltinCallProposal.showLessLabel)
            : Clip(lineLimit: AgentActionCard.showAllLineLimit, toggleLabel: BuiltinCallProposal.showAllLabel)
    }

    /// The opened lines after a press on `line`'s toggle.
    static func toggling(_ line: AgentActionCard.BuiltinLine, in shown: Set<AgentActionCard.BuiltinLine>) -> Set<AgentActionCard.BuiltinLine> {
        shown.contains(line) ? shown.subtracting([line]) : shown.union([line])
    }

    private static let diffMaxHeight: CGFloat = 260
}
