import ChatWire
import SwiftUI
import WatchtowerDesign

/// The agent browser's cards on the shared card (#3215, mockup states 9 and 10 of
/// `docs/design/mockups/webkit-agent-browser/`): a grant card names the sites, quotes the agent's reason and offers the
/// four ways to allow, with the sites editable first; a sign-in card sends the owner to the browser panel on the Mac and
/// can only be cancelled elsewhere. What the agent wrote is drawn as plain text; its reason is clipped behind
/// **Show all ▸** when long, the sites never are.
extension AgentActionCard {
    /// A pending browser card's buttons, in order.
    public enum BrowserButton: Hashable {
        case allow(BrowserCardProposal.Option)
        case openPanel
        case done
        /// Deny on a grant card, Cancel on a sign-in one.
        case reject
    }

    /// What a pending card offers: the options only where the screen sends an answer and the card came whole, with a
    /// digest to pin (AGENT-07); the panel and Done only where the panel is. Reject always.
    public static func browserButtons(
        for action: ChatAgentAction, proposal: BrowserCardProposal?, services: ChatApprovalServices
    ) -> [BrowserButton] {
        guard action.isPending else { return [] }
        guard proposal != nil, action.approveDigest != nil else { return [.reject] }
        if action.tool == BrowserCardProposal.signinTool {
            guard services.finishesBrowserSignin else { return [.reject] }
            return (services.openBrowserPanel == nil ? [] : [.openPanel]) + [.done, .reject]
        }
        return (services.answersBrowserGrant ? BrowserCardProposal.Option.allCases.map(BrowserButton.allow) : []) + [.reject]
    }

    static func browserButtonTitle(_ button: BrowserButton, tool: String) -> String {
        switch button {
        case .allow(let option): option.title
        case .openPanel: "Open the panel"
        case .done: "Done"
        case .reject: tool == BrowserCardProposal.signinTool ? "Cancel" : "Deny"
        }
    }

    /// The line that says what the pending card waits for, or where to answer it instead.
    public static func browserHint(
        for action: ChatAgentAction, services: ChatApprovalServices, hostText: ChatHostText
    ) -> String? {
        guard action.isPending else { return nil }
        if action.tool == BrowserCardProposal.signinTool {
            return services.finishesBrowserSignin
                ? "Sign in in the Browser panel of this chat, then press Done. Your password never reaches the agent."
                : hostText.browserSigninElsewhere
        }
        guard BrowserCardProposal(action: action) != nil else { return hostText.proposalCut }
        return services.answersBrowserGrant
            ? "The agent waits for your answer. Cookies from Chrome or Firefox come on top of your saved logins."
            : hostText.browserGrantElsewhere
    }

    /// The card's facts: the sites and, quoted, the agent's reason. A waiting sign-in card's title names its site
    /// already; a settled one's is cut to one line, so its details name it.
    static func browserLines(for action: ChatAgentAction, proposal: BrowserCardProposal?) -> [BuiltinLine] {
        guard let proposal else { return [] }
        let sites = proposal.hosts.joined(separator: ", ")
        if action.tool == BrowserCardProposal.signinTool {
            return action.isPending && headlineNames(sites, action) ? [] : [BuiltinLine(.plain, sites)]
        }
        let allowed = proposal.option.map { [BuiltinLine(.secondary, $0.rawValue)] } ?? []
        return [BuiltinLine(.plain, sites)]
            + (proposal.reason.isEmpty ? [] : [BuiltinLine(.secondary, "“\(proposal.reason)”")]) + allowed
    }

    /// How a fact is clipped: the agent's reason when long, the sites never — Allow covers every one of them.
    static func browserClip(_ line: BuiltinLine, shownWhole: Set<BuiltinLine>) -> BuiltinCallDetails.Clip? {
        line.kind == .plain ? nil : BuiltinCallDetails.clip(line, shownWhole: shownWhole)
    }

    /// What a typed site covers, as Go grants it (`grantDomain`); shown under the open editor.
    static func browserSitesNote(editing: Bool) -> String? {
        editing ? "A site includes all its subdomains. A path after it is ignored." : nil
    }

    private static func headlineNames(_ sites: String, _ action: ChatAgentAction) -> Bool {
        BrowserCardProposal.headline(for: action).hasSuffix(sites)
    }

    /// The facts as the card draws them now: the sites asked for give way to the open editor, so the only list on the
    /// card is the one Allow sends.
    func shownBrowserLines(_ proposal: BrowserCardProposal?) -> [BuiltinLine] {
        let lines = Self.browserLines(for: action, proposal: proposal)
        guard let proposal, drafts.sites != nil, offersSitesEditor(proposal) else { return lines }
        return lines.filter { $0.kind != .plain }
    }

    /// The options can be pressed here, so the sites can be edited first.
    private func offersSitesEditor(_ proposal: BrowserCardProposal) -> Bool {
        Self.browserButtons(for: action, proposal: proposal, services: services).contains(.allow(.noCookies))
            && Self.availability(state) != .hidden && state?.approveNote == nil
    }

    @ViewBuilder
    func browserContent(_ proposal: BrowserCardProposal?) -> some View {
        let lines = shownBrowserLines(proposal)
        if !lines.isEmpty { BrowserCardLines(lines: lines) }
        if let proposal, offersSitesEditor(proposal) { sitesEditor(proposal) }
        if let hint = Self.browserHint(for: action, services: services, hostText: hostText) {
            Text(hint)
                .font(.callout)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
                .accessibilityIdentifier("agentAction.browserHint")
        }
    }

    /// **Edit sites**: the owner's own list in place of the one asked for. The field grows with it, so no site is out of
    /// view while Allow is live.
    @ViewBuilder
    private func sitesEditor(_ proposal: BrowserCardProposal) -> some View {
        let editing = drafts.sites != nil
        VStack(alignment: .leading, spacing: Spacing.small) {
            if editing {
                TextField("Sites", text: Binding(get: { drafts.sites ?? "" }, set: { text in editDrafts { $0.sites = text } }),
                          axis: .vertical)
                    .lineLimit(1...)
                    .textFieldStyle(.plain)
                    .font(.callout)
                    .padding(Spacing.small)
                    .background(ApprovalEditorChrome.background, in: RoundedRectangle(cornerRadius: Radius.control))
                    .overlay(RoundedRectangle(cornerRadius: Radius.control).stroke(ApprovalEditorChrome.stroke))
                    .autocorrectionDisabled()
                    .accessibilityIdentifier("agentAction.browserSites")
            }
            if let note = Self.browserSitesNote(editing: editing) {
                Text(note).font(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
            }
            Button(editing ? "Use the sites asked for" : "Edit sites") {
                editDrafts { $0.sites = editing ? nil : proposal.hosts.joined(separator: ", ") }
            }
            .approvalLinkStyle()
            .font(.caption)
            .accessibilityIdentifier("agentAction.browserEditSites")
        }
        .disabled(Self.availability(state) != .live)
    }

    /// One press. A grant goes out with the sites as edited on this very row (`drafts`).
    func pressBrowser(_ button: BrowserButton, proposal: BrowserCardProposal?) {
        switch button {
        case .allow(let option):
            #if os(macOS)
            ComposedText.commit()
            #endif
            if let answer = proposal?.answer(option, sites: drafts.sites) { services.decide(action, .answer(answer)) }
        case .openPanel: services.openBrowserPanel?(action)
        case .done: services.decide(action, .answer(.signinDone))
        case .reject: services.decide(action, .reject)
        }
    }

    /// The buttons on one line where they fit, stacked otherwise; stacked on the phone. A screen that may not approve
    /// draws its note in the options' place.
    @ViewBuilder
    func browserButtonRow(_ proposal: BrowserCardProposal?) -> some View {
        let offered = Self.browserButtons(for: action, proposal: proposal, services: services)
        let note = offered.count > 1 ? state?.approveNote : nil
        let buttons = note == nil ? offered : [.reject]
        let row = ForEach(buttons, id: \.self) { button in
            browserButton(button, prominent: button == buttons.first && button != .reject, proposal: proposal)
        }
        let stack = VStack(alignment: .leading, spacing: Spacing.regular) {
            if let note {
                Text(note).font(.caption).foregroundStyle(.secondary).accessibilityIdentifier("agentAction.approveNote")
            }
            row
        }
        if Self.builtinButtonsStacked || note != nil {
            stack
        } else {
            ViewThatFits(in: .horizontal) {
                HStack(spacing: Spacing.regular) { row }
                stack
            }
        }
    }

    private func browserButton(_ button: BrowserButton, prominent: Bool, proposal: BrowserCardProposal?) -> some View {
        var help = ""
        var unanswerable = false
        if case .allow(let option) = button {
            help = option.help
            unanswerable = proposal?.answer(option, sites: drafts.sites) == nil
        }
        return style.approvalButton(Self.browserButtonTitle(button, tool: action.tool), prominent: prominent) {
            pressBrowser(button, proposal: proposal)
        }
        .disabled(unanswerable)
        .help(help)
        .accessibilityIdentifier(button == .reject ? "chat.approval.reject" : "chat.approval.browser")
    }
}

/// A browser card's facts: the sites whole, a long reason clipped to three lines behind **Show all ▸**.
private struct BrowserCardLines: View {
    let lines: [AgentActionCard.BuiltinLine]
    @State private var shownWhole: Set<AgentActionCard.BuiltinLine> = []

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            ForEach(lines, id: \.self) { line in
                let clip = AgentActionCard.browserClip(line, shownWhole: shownWhole)
                Text(verbatim: line.text)
                    .font(.callout)
                    .foregroundStyle(line.kind == .plain ? .primary : .secondary)
                    .textSelection(.enabled)
                    .lineLimit(clip?.lineLimit)
                    .fixedSize(horizontal: false, vertical: true)
                if let clip {
                    Button(clip.toggleLabel) { shownWhole = BuiltinCallDetails.toggling(line, in: shownWhole) }
                        .approvalLinkStyle()
                        .font(.caption)
                        .accessibilityIdentifier("agentAction.browserShowAll")
                }
            }
        }
    }
}
