import SwiftUI
import WatchtowerInterface

/// The quiet start's lines the Inbox root draws over its list (quiet start spec §1.5, §1.8; mockup screens 8 and
/// 13): the line about the one-time clearing, in every setup state and under every filter, and the setup line in the
/// empty state (with cards, the list draws that one below what waits, `InboxPhoneList.parts`). A Mac that sends no
/// `setup` (an older one) draws neither.
struct InboxQuietStart: Equatable {
    /// The clearing line; nil when there is nothing to say, when this phone closed it, and in the states that draw
    /// no Inbox (loading, an older hub, the organization's policy).
    let clearing: InboxFreshStartNotice?
    /// "Set up the Inbox on your Mac" over the empty state's message: a new user's Inbox is empty.
    let showsSetupLine: Bool

    /// `closedAt`: the clearing whose line this phone closed (`InboxCenter.freshStartClosedAt`).
    init(state: InboxTabState, setup: FeedSetup?, closedAt: Int64) {
        let (drawsInbox, isEmpty) = switch state {
        case .ready, .macAway: (true, false)
        case .empty: (true, true)
        case .loading, .tooOld, .policyOff: (false, false)
        }
        clearing = drawsInbox ? setup.flatMap { InboxFreshStartNotice.line(setup: $0, closedAt: closedAt) } : nil
        showsSetupLine = isEmpty && setup?.isNew == true
    }
}

/// The line about the clearing as a card (mockup screen 13): its title once the clearing is done, the text, why the
/// last try failed, and Close once it can be closed (`InboxFreshStartNotice.closes`). Never the waiting tone: it
/// waits for nothing.
struct InboxFreshStartCard: View {
    let notice: InboxFreshStartNotice
    /// Close, with the clearing's moment to keep.
    let close: (Int64) -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            if let title = notice.title {
                Text(title).font(TypeScale.rowEmphasis)
                Text(notice.text).font(TypeScale.meta).foregroundStyle(.secondary)
            } else {
                Text(notice.text).font(TypeScale.rowTitle)
            }
            if let failure = notice.failure {
                Text(failure).font(TypeScale.meta).foregroundStyle(PhoneTone.red.color)
            }
            if let closes = notice.closes {
                Button(TuneText.close) { close(closes) }
                    .font(TypeScale.meta)
                    .frame(minHeight: PhoneMetrics.minTouch)
                    .contentShape(Rectangle())
                    // The touch target reaches the card's edge: its own height is the space under the text.
                    .padding(.bottom, -Card.padding.bottom)
            }
        }
        .fixedSize(horizontal: false, vertical: true)
        .card()
        .padding(.top, Spacing.regular)
        .accessibilityIdentifier("inbox.freshStart")
    }
}

/// "Set up the Inbox on your Mac" (mockup screen 8), while the Inbox is not set up: a card with no button, the
/// setup being the Mac's.
struct InboxSetupLine: View {
    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            Text(InboxPhoneText.setupTitle).font(TypeScale.rowEmphasis)
            Text(InboxPhoneText.setupText).font(TypeScale.meta).foregroundStyle(.secondary)
        }
        .fixedSize(horizontal: false, vertical: true)
        .card()
        .padding(.top, Spacing.regular)
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("inbox.setupLine")
    }
}
