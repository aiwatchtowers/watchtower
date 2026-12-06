import SwiftUI
import WatchtowerCore

/// Home's Learn Watchtower block (Home switches spec §4, D4): up to three
/// unseen cards side by side, each with its title, one line of text and the
/// card's own primary button (Show me for a screen); "N of M new to you" and
/// See all, which opens `LearnAllSheet`. No Got it here: it stays in See all.
/// The cards take the height the grid gives the block.
struct LearnZoneView: View {
    let selection: LearnSelection
    let actions: LearnZoneActions
    @State private var showsAll: Bool

    static let title = "Learn Watchtower"

    init(selection: LearnSelection, actions: LearnZoneActions, showsAll: Bool = false) {
        self.selection = selection
        self.actions = actions
        _showsAll = State(initialValue: showsAll)
    }

    var body: some View {
        HomeZone(title: Self.title, detail: Self.detail(selection)) {
            Button("See all ›") { showsAll = true }
        } content: {
            HStack(alignment: .top, spacing: Spacing.regular) {
                ForEach(selection.home) { pick in
                    LearnBlockCard(pick: pick) { actions.primary(pick) }
                }
            }
            .frame(maxHeight: .infinity, alignment: .top)
            .homeZoneInset()
            .padding(.top, Spacing.small)
        }
        .sheet(isPresented: $showsAll) {
            LearnAllSheet(selection: selection, actions: actions) { showsAll = false }
        }
    }

    /// "3 of 8 new to you": the cards shown of the unseen ones.
    static func detail(_ selection: LearnSelection) -> String {
        "\(selection.home.count) of \(selection.total - selection.seenCount) new to you"
    }

    /// The Learn screen's own primary for the card, with a screen named
    /// "Show me" on Home.
    static func buttonTitle(_ pick: LearnPick) -> String {
        let primary = LearnPrimary(pick)
        if case .nav = primary { return "Show me" }
        return LearnText.primaryTitle(primary)
    }
}

/// One card of the Learn block: title, its text on a few lines, the button
/// at the bottom.
struct LearnBlockCard: View {
    let pick: LearnPick
    let onPrimary: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            Text(LearnText.styled(pick.card.title))
                .font(.callout.weight(.semibold))
                .lineLimit(2)
            Text(LearnText.styled(LearnText.text(pick)))
                .font(.caption)
                .foregroundStyle(.secondary)
                .lineLimit(3)
                .fixedSize(horizontal: false, vertical: true)
            Spacer(minLength: Spacing.regular)
            Button(LearnZoneView.buttonTitle(pick), action: onPrimary)
                .buttonStyle(.kitQuiet)
                .controlSize(.small)
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        .card()
    }
}

/// What the Learn Watchtower block and its list (`LearnAllSheet`) do;
/// `HomeContent` stays closure-driven.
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
