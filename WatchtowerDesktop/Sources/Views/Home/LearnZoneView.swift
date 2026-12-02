import SwiftUI
import WatchtowerCore

/// What the Learn Watchtower list (`LearnAllSheet`, opened from Home's
/// links line) does; `HomeContent` stays closure-driven.
struct LearnZoneActions {
    /// The card's main button (`LearnPrimary`).
    var primary: (LearnPick) -> Void
    var gotIt: (String) -> Void
    var showAgain: (String) -> Void

    static let none = Self(primary: { _ in }, gotIt: { _ in }, showAgain: { _ in })
}

/// NEW IN X.Y / UPDATED IN X.Y; nothing on an ordinary card.
struct LearnBadge: View {
    let variant: LearnVariant

    var body: some View {
        switch variant {
        case .normal: EmptyView()
        case .new(let version): Chip(text: "NEW IN \(version)", color: Tone.success)
        case .updated(let version, _): Chip(text: "UPDATED IN \(version)", color: Tone.warning)
        }
    }
}

/// The Learn views' text and symbols.
enum LearnText {
    /// The button's title; a nav screen is named by its sidebar title.
    static func primaryTitle(_ primary: LearnPrimary) -> String {
        primary.title(screenTitle: screenTitle)
    }

    /// A `watchtower-nav` screen's name: the sidebar title, or the Inbox
    /// filter an old screen name opens.
    static func screenTitle(_ screen: String) -> String? {
        if let destination = SidebarDestination(rawValue: screen) { return destination.title }
        switch screen {
        case "briefings": return "Briefing"
        case "dayPlan", "day-plan": return "Day Plan"
        case "tracks": return "Tracks"
        case "ideas": return "Ideas"
        default: return nil
        }
    }

    /// A card's string with its inline markdown (`**bold**`, `` `code` ``)
    /// applied; the plain string when it does not parse.
    static func styled(_ string: String) -> AttributedString {
        let options = AttributedString.MarkdownParsingOptions(interpretedSyntax: .inlineOnlyPreservingWhitespace)
        return (try? AttributedString(markdown: string, options: options)) ?? AttributedString(string)
    }

    /// An updated card shows what changed.
    static func text(_ pick: LearnPick) -> String {
        if case .updated(_, let text) = pick.variant { return text }
        return pick.card.text
    }

    static func areaTitle(_ area: LearnArea) -> String {
        switch area {
        case .communication: "Communication"
        case .meetings: "Meetings"
        case .tasks: "Tasks"
        case .development: "Development"
        case .assistant: "Assistant"
        case .planning: "Planning"
        case .automations: "Automations"
        case .iphone: "iPhone"
        case .setup: "Setup"
        }
    }

    static func symbol(_ area: LearnArea) -> String {
        switch area {
        case .communication: "bubble.left.and.bubble.right"
        case .meetings: "waveform"
        case .tasks: "checklist"
        case .development: "hammer"
        case .assistant: "sparkles"
        case .planning: "sun.max"
        case .automations: "gearshape.2"
        case .iphone: "iphone"
        case .setup: "slider.horizontal.3"
        }
    }
}
