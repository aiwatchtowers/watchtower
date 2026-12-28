import SwiftUI
import UIKit
import WatchtowerKit

/// Every colour the phone's screens draw (mobile POC spec §14, design pass
/// spec §2.2). Session tones map exactly to `SessionStatePresentation.Tone`;
/// `accent` is system blue; `purple` is a session Ready to check (#534), the
/// Mac working on a phone recording, or a snoozed target; `teal` is a target in review and `gray`
/// a dismissed one (the Mac's target model table).
///
/// Orange is for waiting-for-you and ask elements only. This file is the
/// only place under `Sources/Features/` and `Sources/DesignSystem/` allowed
/// to name it (SwiftLint `orange_outside_phone_tone`): screens get it as
/// `waitingForYou` or from a session record's published tone.
enum PhoneTone: Equatable, Sendable {
    case green, orange, blue, red, purple, teal, gray, secondary, accent
    /// The primary label colour: an unread chat's dot (iPhone chat mockup 1a).
    case primary

    /// The tone of every waiting-for-you and ask element.
    static let waitingForYou = Self.orange
    /// The swap line of a Mac's memory chart (mac load mockup): a data series, no state.
    static let swapLine = Self.orange
    /// The tab bar's open-ask badge.
    static let waitingBadgeColor = UIColor.systemOrange

    /// The Mac's published tone; one from a newer Mac draws secondary.
    init(_ tone: TerminalSessionState.Tone) {
        switch tone {
        case .green: self = .green
        case .orange: self = .orange
        case .blue: self = .blue
        case .red: self = .red
        case .purple: self = .purple
        default: self = .secondary
        }
    }

    /// An Inbox card block's tone (`ArtifactTone`): the only way a card's
    /// script picks a colour on the phone. The Mac's `Tone.artifact(_:)`
    /// colours, except `accent`, which is the mockup's purple (§4 `.t-accent`):
    /// the phone's accent is system blue, the same as `info`. `warning` is
    /// the card's own word (mockup §4's tone pill), named here so screens
    /// never name orange.
    static func artifact(_ tone: ArtifactTone) -> Self {
        switch tone {
        case .neutral: .secondary
        case .info: .blue
        case .success: .green
        case .warning: .orange
        case .danger: .red
        case .accent: .purple
        }
    }

    /// A usage line's, tile's or limit's tone (iPhone usage spec): near or
    /// projected to reach a limit is orange, a reached one red, numbers the
    /// Mac has not refreshed gray.
    static func usage(_ tone: UsageTone) -> Self {
        switch tone {
        case .normal: .secondary
        case .warning: .orange
        case .critical: .red
        case .stale: .gray
        }
    }

    /// The status colours come from the Desktop's `Tone.status(_:)` table
    /// (one copy in WatchtowerDesign); orange stays named here only.
    var color: Color {
        switch self {
        case .green: Tone.status("green")
        case .orange: .orange
        case .blue: Tone.status("blue")
        case .red: Tone.status("red")
        case .purple: Tone.status("purple")
        case .teal: Tone.status("teal")
        case .gray: Tone.status("gray")
        case .secondary: .secondary
        case .accent: .accentColor
        case .primary: .primary
        }
    }
}

/// The phone's opaque surfaces.
enum PhoneSurface {
    /// What an opaque bar or a floating bar over scrolling rows sits on.
    static let page = Color(.systemBackground)
    /// The chat's reply bubble (mockup `.it`): #e9e9eb in light, #262629 in dark. `Fill.rest` is too faint on black.
    static let replyBubble = Color(uiColor: UIColor { traits in
        traits.userInterfaceStyle == .dark
            ? UIColor(red: 0x26 / 255, green: 0x26 / 255, blue: 0x29 / 255, alpha: 1)
            : UIColor(red: 0xE9 / 255, green: 0xE9 / 255, blue: 0xEB / 255, alpha: 1)
    })
}

/// What a coloured element is, decided by the screen model from the data it
/// shows and independent of the tone it paints. Only waiting and ask
/// elements, and a session record in a waiting state, may be orange.
enum ToneRole: Equatable {
    case waiting
    case ask
    /// A session dot or label; `isWaiting` from the record's state kind and
    /// open asks, never from its tone.
    case session(isWaiting: Bool)
    case status
    case priority
    case progress
    case mac
    case info
    /// A Record control or the recording state (red).
    case recording
}

/// One coloured element of a screen model: what the view paints and what it
/// is.
struct ToneUse: Equatable {
    let element: String
    let tone: PhoneTone
    let role: ToneRole

    var isWaitingOrAsk: Bool {
        switch role {
        case .waiting, .ask: true
        case let .session(isWaiting): isWaiting
        case .status, .priority, .progress, .mac, .info, .recording: false
        }
    }
}

/// A short age: "12s", "5m", "3h", "2d".
enum CompactAge {
    static func string(from date: Date, now: Date) -> String {
        let seconds = max(0, Int(now.timeIntervalSince(date)))
        switch seconds {
        case ..<60: return "\(seconds)s"
        case ..<3_600: return "\(seconds / 60)m"
        case ..<86_400: return "\(seconds / 3_600)h"
        default: return "\(seconds / 86_400)d"
        }
    }
}
