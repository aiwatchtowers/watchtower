import SwiftUI
import WatchtowerCore
import WatchtowerInterface

/// The Inbox card pane (Inbox redesign spec §2 "Card pane", mockup §1, §2,
/// §7): the Workbench session view's header (`InboxCardHeader`) and, while
/// a card is shown, its status bar (`InboxCardStatusBar`), over the shown
/// segment's body, all on the session view's dark working surface.
struct InboxCardPane<Content: View>: View {
    static var identifier: String { "inbox.cardPane" }

    let vm: ActionStripViewModel
    let title: String
    /// A card (or the gone state) is shown: the status bar is drawn.
    let showsStatusBar: Bool
    /// Segments and ⋯ in the header (off under an opened aux pane).
    var showsCardControls = true
    /// The Tune icon's state and toggle; nil draws none.
    var tune: (isOpen: Bool, toggle: () -> Void)?
    var onCardAction: (InboxCardCommand) -> Void = { _ in }
    var statusExtra: AnyView?
    @ViewBuilder let content: () -> Content

    var body: some View {
        VStack(spacing: 0) {
            InboxCardHeader(vm: vm, title: title, tune: tune, showsCardControls: showsCardControls)
            Divider()
            if showsStatusBar {
                InboxCardStatusBar(vm: vm, onCardAction: onCardAction, trailingExtra: statusExtra)
                Divider()
            }
            content()
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top)
        }
        .detailBackground()
        .accessibilityIdentifier(Self.identifier)
    }
}

/// The selected card left the feed (handled on another device, closed by
/// its automation): it says so and the selection stays. With the list
/// hidden it offers the way back to it.
struct InboxCardGoneView: View {
    let listHidden: Bool
    let onShowList: () -> Void

    var body: some View {
        VStack(spacing: Spacing.regular) {
            Image(systemName: "tray")
                .font(.system(size: IconSize.composerLarge))
                .foregroundStyle(.tertiary)
                .accessibilityHidden(true)
            Text("This card is gone")
                .font(.title3.weight(.semibold))
            Text("It was handled on another device or closed by its automation.")
                .font(.callout)
                .foregroundStyle(.secondary)
                .multilineTextAlignment(.center)
            if listHidden {
                Text("The list is hidden.")
                    .font(.callout)
                    .foregroundStyle(.secondary)
                Button("Show List", action: onShowList)
                    .buttonStyle(.kitSecondary)
            }
        }
        .padding(Spacing.page)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .accessibilityIdentifier("inbox.cardGone")
    }
}

/// A History day the feed no longer lists (deleted meanwhile): nothing to
/// show, and the way back to the feed's own brief.
struct InboxNothingForThisDay: View {
    let onBack: () -> Void

    var body: some View {
        VStack(spacing: Spacing.regular) {
            Text("Nothing for this day.")
                .font(.callout)
                .foregroundStyle(.secondary)
            Button("Back to Today", action: onBack)
                .buttonStyle(.kitSecondary)
        }
        .padding(Spacing.page)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
    }
}

/// A History day whose read failed: why, and Retry (never "Nothing for
/// this day.", which needs an answer for that day).
struct InboxDayReadFailure: View {
    let reason: String
    let onRetry: () -> Void

    var body: some View {
        VStack(spacing: Spacing.regular) {
            Text("Couldn't read this day.")
                .font(.callout.weight(.medium))
            Text(reason)
                .font(.callout)
                .foregroundStyle(.secondary)
                .multilineTextAlignment(.center)
                .textSelection(.enabled)
            Button("Retry", action: onRetry)
                .buttonStyle(.kitSecondary)
        }
        .padding(Spacing.page)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
    }
}

/// The Automation segment (P9): the automation behind the card, and
/// **Open in Automations**, which opens its own card there (run history,
/// Edit, Turn Off). The full card stays in the Automations tab, where its
/// editor and run actions live.
struct InboxAutomationSegment: View {
    let automation: CardAutomation
    let onOpen: (() -> Void)?

    var body: some View {
        InboxCardColumn {
            VStack(alignment: .leading, spacing: Spacing.medium) {
                HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
                    Image(systemName: automation.builtinID.isEmpty ? "gearshape" : "sparkles")
                        .foregroundStyle(.secondary)
                        .accessibilityHidden(true)
                    Text(automation.name.isEmpty ? "Automation" : automation.name)
                        .font(.title3.weight(.semibold))
                        .textSelection(.enabled)
                }
                Text(automation.builtinID.isEmpty ? "Your automation · result to the Inbox"
                                                  : "Built-in · result to the Inbox")
                    .font(.callout)
                    .foregroundStyle(.secondary)
                if let onOpen {
                    Button("Open in Automations", action: onOpen)
                        .buttonStyle(.kitSecondary)
                        .controlSize(.small)
                        .help("Its runs, recipe and settings in the Automations tab")
                }
            }
        }
    }
}
