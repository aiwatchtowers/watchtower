import ChatUI
import SwiftUI

/// The phone's look for the shared chat views (unified chat spec §14, D18): `ChatUI` draws its buttons, cards and
/// chips through this, from the phone's DesignSystem (`Card`, `ChatCardButtonStyle`, the chip on `Fill.card`).
/// Injected once on the conversation screen and its sheets (`ChatConversationView.style`).
struct PhoneChatStyle: ChatUIStyle {
    /// Which chat it draws: the Watchman chat's round button, Send and Stop, is in Watchman's purple.
    enum Look { case chat, watchman }
    var look = Look.chat

    func primaryButton(_ title: String, action: @escaping () -> Void) -> AnyView {
        AnyView(Button(title, action: action).buttonStyle(ChatCardButtonStyle(fill: PhoneTone.accent.color, label: .white)))
    }

    func secondaryButton(_ title: String, action: @escaping () -> Void) -> AnyView {
        AnyView(Button(title, action: action).buttonStyle(ChatCardButtonStyle(fill: Fill.card, label: .primary)))
    }

    func card<C: View>(@ViewBuilder _ content: () -> C) -> AnyView {
        AnyView(content().card())
    }

    func chip(_ title: String) -> AnyView {
        AnyView(
            Text(title)
                .font(TypeScale.pill)
                .lineLimit(1)
                // After the line limit, on the view: `Text`'s own `.secondary` would dim the owner bubble's white.
                .foregroundStyle(.secondary)
                .padding(.horizontal, Spacing.regular)
                .padding(.vertical, Spacing.small)
                .background(Fill.card, in: Capsule())
        )
    }

    /// A file waiting in the composer (mockup 2b's pill): its upload in flight, Retry on a refused upload, remove.
    func attachmentChip(_ chip: ChatAttachmentChipContent) -> AnyView {
        AnyView(
            HStack(spacing: Spacing.small) {
                if !chip.icon.isEmpty { Image(systemName: chip.icon) }
                Text(chip.name).lineLimit(1)
                switch chip.state {
                case .importing: ProgressView().controlSize(.mini)
                case .failed: if let retry = chip.onRetry { Button(ChatsGateModel.retry, action: retry) }
                case .attached: EmptyView()
                }
                if let remove = chip.onRemove {
                    Button(action: remove) { Image(systemName: "xmark") }
                        .disabled(chip.removeDisabled)
                        .accessibilityLabel(ChatConversationView.removeFileLabel)
                }
            }
            .font(TypeScale.pill)
            .foregroundStyle(.secondary)
            .padding(.horizontal, Spacing.regular)
            .padding(.vertical, Spacing.small)
            .background(Fill.card, in: Capsule())
        )
    }
}

// MARK: - The composer

extension PhoneChatStyle {
    /// Model and project are in the chat's title.
    var routingInTitle: Bool { true }
    /// The Watchman chat's way down sits in its own strip under the feed, never over a line.
    var jumpButtonInStrip: Bool { look == .watchman }

    /// One round button: an arrow to send, a square to stop.
    func sendStopButton(isStreaming: Bool, active: Bool, action: @escaping () -> Void) -> AnyView {
        AnyView(
            Button(action: action) {
                Image(systemName: isStreaming ? "stop.fill" : "arrow.up")
            }
            .buttonStyle(ChatRoundButtonStyle(tone: look == .watchman ? .purple : .accent))
            .disabled(!active)
            .accessibilityLabel(isStreaming ? ChatComposerModel.stopLabel : ChatComposerModel.sendLabel)
            .accessibilityIdentifier(isStreaming ? "chat.composer.stop" : "chat.composer.send")
        )
    }
}

/// The rows of a messenger: the owner's words in an accent bubble on the right, the tower's in a grey one on the left.
extension PhoneChatStyle {
    /// Three white levels: the bubble's chips and files ask for `.secondary`, which stays white on the accent.
    func ownerBubble(_ content: AnyView) -> AnyView {
        AnyView(
            Self.bubble(content.foregroundStyle(.white, .white, .white).tint(.white), fill: ChatBubble.fill(.owner) ?? .accentColor)
                .padding(.leading, bubbleInset)
        )
    }

    func replyBubble(_ content: AnyView) -> AnyView {
        AnyView(Self.bubble(HuggingWidth { content }, fill: PhoneSurface.replyBubble).padding(.trailing, bubbleInset))
    }

    private static func bubble(_ content: some View, fill: Color) -> some View {
        content
            .padding(.horizontal, Spacing.medium)
            .padding(.vertical, Spacing.regular)
            .background(fill, in: RoundedRectangle(cornerRadius: Radius.bubble, style: .continuous))
    }

    /// What the tower did is a quiet line over its answer.
    var stepsFirst: Bool { true }
    var actionsInMenu: Bool { true }
    var bubbleInset: CGFloat { Spacing.hero }
    var stepsHeaderColor: Color? { PhoneTone.secondary.color }

    /// The error's words and buttons without a card of their own: the reply's bubble is around them.
    func errorCard(_ content: ChatErrorCardContent) -> AnyView? {
        AnyView(VStack(alignment: .leading, spacing: Spacing.small) {
            Label(content.message, systemImage: "exclamationmark.triangle")
                .font(.callout)
                .foregroundStyle(PhoneTone.red.color)
                .chatVoiceOverActions()
            if let detail = content.detail {
                Text(detail)
                    .font(.caption)
                    .foregroundStyle(PhoneTone.secondary.color)
                    .chatSelectableText()
                    .chatVoiceOverActions()
            }
            // Under each other where the text is too large for one line.
            ViewThatFits(in: .horizontal) {
                HStack(spacing: Spacing.regular) { errorButtons(content) }
                VStack(alignment: .leading, spacing: Spacing.regular) { errorButtons(content) }
            }
        })
    }

    @ViewBuilder
    private func errorButtons(_ content: ChatErrorCardContent) -> some View {
        if let retry = content.retry {
            secondaryButton(ErrorPartView.retryLabel, action: retry).accessibilityIdentifier("chat.error.retry")
        }
        if let continueStopped = content.continueStopped {
            secondaryButton(ErrorPartView.continueLabel, action: continueStopped)
        }
        if let reviewActions = content.reviewActions {
            secondaryButton(ErrorPartView.reviewActionsLabel, action: reviewActions)
        }
    }
}

/// Its content at the width it needs, at most the offered one: an answer's text fills any width it is given
/// (`MarkdownRuns`), a bubble hugs a short one. A wide table or code line gets the offered width and scrolls in it.
private struct HuggingWidth: Layout {
    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
        guard let content = subviews.first else { return .zero }
        return content.sizeThatFits(ProposedViewSize(width: width(of: content, in: proposal.width), height: nil))
    }

    func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
        subviews.first?.place(at: bounds.origin, proposal: ProposedViewSize(width: bounds.width, height: nil))
    }

    private func width(of content: LayoutSubview, in offered: CGFloat?) -> CGFloat {
        let needed = content.sizeThatFits(.unspecified).width
        return offered.map { min(needed, $0) } ?? needed
    }
}

extension PhoneChatStyle {
    /// The approval card's header on every phone surface (the chat and the Inbox, mobile Inbox spec §12.5): the
    /// status beside the title while both fit on one line, under it otherwise, so a long title is never cut. In the chat
    /// the kind's title sits over the action's headline as a small label.
    func approvalHeader(_ header: ChatApprovalHeader) -> AnyView {
        let title = VStack(alignment: .leading, spacing: Spacing.tight) {
            if let label = header.label {
                Text(label).font(.caption).foregroundStyle(PhoneTone.secondary.color)
            }
            Text(header.title).font(.callout.weight(.semibold))
        }
        let status = Text(header.status)
            .font(.caption)
            .foregroundStyle(Self.headerTone(header.kind))
            .accessibilityIdentifier("agentAction.status")
        return AnyView(ViewThatFits(in: .horizontal) {
            HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
                title
                Spacer(minLength: Spacing.regular)
                status
            }
            VStack(alignment: .leading, spacing: Spacing.small) {
                title.fixedSize(horizontal: false, vertical: true)
                status.fixedSize(horizontal: false, vertical: true)
            }
        })
    }

    /// The header status's tone: orange only while the card waits for the owner.
    static func headerTone(_ kind: ChatApprovalHeader.Kind) -> Color {
        switch kind {
        case .waiting: PhoneTone.waitingForYou.color
        case .done: PhoneTone.green.color
        case .failed: PhoneTone.red.color
        case .neutral: PhoneTone.secondary.color
        }
    }

    /// An answered action's row in a reply's "Worked" list: the header's tones.
    func approvalRowTone(_ kind: ChatApprovalHeader.Kind) -> Color { Self.headerTone(kind) }

    /// A failed proposal's retry note: secondary, never orange (orange means only "waiting for you" on the phone).
    func approvalRetryNote(_ text: String) -> AnyView {
        AnyView(Text(text).font(.caption).foregroundStyle(PhoneTone.secondary.color))
    }
}

extension ChatHostText {
    /// The phone names the tower in the shared chat's lines (#1783): its name, "your tower" without one.
    static func phone(_ hubName: String) -> ChatHostText {
        var text = ChatHostText(hostName: TowerText.name(hubName))
        text.browserSigninElsewhere = ChatText.browserSignin
        return text
    }
}

/// A compact button inside a chat card (an approval's Approve and Reject, a question's Send): the row radius, a
/// filled background and a label colour, dimmed while pressed and when off.
struct ChatCardButtonStyle: ButtonStyle {
    let fill: Color
    let label: Color

    func makeBody(configuration: Configuration) -> some View {
        ChatCardButtonLabel(configuration: configuration, fill: fill, label: label)
    }
}

private struct ChatCardButtonLabel: View {
    let configuration: ButtonStyleConfiguration
    let fill: Color
    let label: Color
    @Environment(\.isEnabled) private var isEnabled

    var body: some View {
        configuration.label
            .font(TypeScale.rowEmphasis)
            .foregroundStyle(isEnabled ? label : Color.secondary)
            .padding(.horizontal, Spacing.medium)
            .frame(minHeight: PhoneMetrics.minTouch - Spacing.regular)
            .background(isEnabled ? fill : Fill.card, in: RoundedRectangle(cornerRadius: Radius.row, style: .continuous))
            .opacity(configuration.isPressed ? PhoneOpacity.pressed : 1)
    }
}

/// The composer's round button: a symbol in an accent circle of the touch size, on the card fill when off.
private struct ChatRoundButtonStyle: ButtonStyle {
    let tone: PhoneTone

    func makeBody(configuration: Configuration) -> some View {
        ChatRoundButtonLabel(configuration: configuration, tone: tone)
    }
}

private struct ChatRoundButtonLabel: View {
    let configuration: ButtonStyleConfiguration
    let tone: PhoneTone
    @Environment(\.isEnabled) private var isEnabled

    var body: some View {
        configuration.label
            .font(TypeScale.rowEmphasis)
            .foregroundStyle(isEnabled ? Color.white : Color.secondary)
            .frame(width: PhoneMetrics.minTouch, height: PhoneMetrics.minTouch)
            .background(isEnabled ? tone.color : Fill.card, in: Circle())
            .contentShape(Circle())
            .opacity(configuration.isPressed ? PhoneOpacity.pressed : 1)
    }
}
