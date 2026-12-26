import ChatUI
import SwiftUI

/// The phone's look for the shared chat views (unified chat spec §14, D18): `ChatUI` draws its buttons, cards and
/// chips through this, from the phone's DesignSystem (`Card`, `ChatCardButtonStyle`, the chip on `Fill.card`).
/// Injected once on the conversation screen and its sheets (`ChatConversationView.style`).
struct PhoneChatStyle: ChatUIStyle {
    /// The composer's Send: the accent, purple in the Watchman chat.
    var sendTone: PhoneTone = .accent

    func primaryButton(_ title: String, action: @escaping () -> Void) -> AnyView {
        AnyView(Button(title, action: action).buttonStyle(ChatCardButtonStyle(fill: PhoneTone.accent.color, label: .white)))
    }

    func secondaryButton(_ title: String, action: @escaping () -> Void) -> AnyView {
        AnyView(Button(title, action: action).buttonStyle(ChatCardButtonStyle(fill: Fill.card, label: .primary)))
    }

    func sendStopButton(isStreaming: Bool, active: Bool, action: @escaping () -> Void) -> AnyView {
        if isStreaming {
            return AnyView(secondaryButton(ChatComposerModel.stopLabel, action: action)
                .disabled(!active)
                .accessibilityIdentifier("chat.composer.stop"))
        }
        return AnyView(Button(ChatComposerModel.sendLabel, action: action)
            .buttonStyle(ChatCardButtonStyle(fill: sendTone.color, label: .white))
            .disabled(!active)
            .accessibilityIdentifier("chat.composer.send"))
    }

    func card<C: View>(@ViewBuilder _ content: () -> C) -> AnyView {
        AnyView(content().card())
    }

    func chip(_ title: String) -> AnyView {
        AnyView(
            Text(title)
                .font(TypeScale.pill)
                .foregroundStyle(.secondary)
                .lineLimit(1)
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
