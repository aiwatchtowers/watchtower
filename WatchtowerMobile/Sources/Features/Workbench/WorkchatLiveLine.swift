import SwiftUI
import WatchtowerKit

/// The workchat's live line at the foot of the screen, over the composer when it shows (#2936, spec 2026-12-13
/// §3.1): what the agent does now, from the `session_chat` payload's `activity` (FEED-05 amended) and the hook
/// state. Shown only while a live session works, with or without a composer (a Codex session, typing off); an ask
/// or a permission prompt says it in its own card, and an idle session has nothing to say.
struct WorkchatLiveLineModel: Equatable {
    enum Kind: Equatable {
        /// The tool running now and its short summary.
        case tool(String, String)
        /// A turn runs with no tool yet, or the Mac sent no live line (an older Mac, a failed read).
        case thinking
        /// Between tools: the last one of this turn.
        case last(String, String)
    }

    let kind: Kind
    /// Where the timer counts from; nil when unknown (no timer).
    let since: Date?
    /// The line may be old (the Mac is away, or the chat is the phone's kept copy): no timer, no pulse.
    let stale: Bool
    /// The stale data's time, when one is known: the row reads "as of <time>". Always nil while not stale.
    let asOf: Date?

    /// Whether the row shows at all; the view's gate, so its second's tick runs only then. The composer plays no
    /// part: a session the phone cannot type to still shows what its agent does.
    static func shows(
        live: Bool,
        stateKind: TerminalSessionState.Kind,
        stateGlyph: String?,
        activity: SessionChat.Activity?,
        fromKeptCopy: Bool
    ) -> Bool {
        live && agentWorks(stateKind: stateKind, stateGlyph: stateGlyph, activity: activity, fromKeptCopy: fromKeptCopy)
    }

    /// The hub sends background work (agents or shells after the turn) and live sub-sessions after the turn as
    /// Working too; the chat's `activity` tells them apart: no turn and no tool running means the main agent sits at
    /// its prompt. Without `activity` (an older hub, no chat read yet) the state decides. A tool running counts as
    /// work either way. The payload carries no read time to compare with `state_at`, so a fresh record's "no turn" is
    /// trusted; its first read of a new turn can lag the hook's Working by one read (T2 kicks that read on the state
    /// change).
    ///
    /// A kept copy's "no turn" may predate a turn started since, on the Mac with no phone bubble to cover it, so there
    /// the hook's Working wins, unless the hub's state glyph marks the Working as background work
    /// (`backgroundGlyphs`): then the copy's "no turn" agrees with the hook and the row stays hidden. Background work
    /// with open asks carries the ask glyph instead, the same as a plain Working with asks; that case is ambiguous and
    /// the row shows.
    static func agentWorks(
        stateKind: TerminalSessionState.Kind, stateGlyph: String?, activity: SessionChat.Activity?, fromKeptCopy: Bool
    ) -> Bool {
        guard stateKind == .working else { return false }
        guard let activity, !activity.turnActive, activity.current == nil else { return true }
        return fromKeptCopy && !backgroundGlyphs.contains(stateGlyph ?? "")
    }

    /// The hub's glyphs for its Working kinds that are not the main agent's turn (`sessionState.glyph()` in
    /// `internal/hub/slices/sources/terminal_session.go`): background agents ("person.2.fill"), background shells
    /// or live sub-sessions ("hourglass"). A plain Working has no glyph, or an ask glyph while asks are open.
    static let backgroundGlyphs: Set<String> = ["person.2.fill", "hourglass"]

    /// nil hides the row. `dataAt` is the stale data's own time (the heartbeat's data time while the Mac is
    /// away, the kept copy's time); without it the newest time the line carries stands in.
    static func make(
        stateKind: TerminalSessionState.Kind,
        stateGlyph: String?,
        stateAt: Date?,
        activity: SessionChat.Activity?,
        macOnline: Bool,
        fromKeptCopy: Bool,
        dataAt: Date? = nil
    ) -> Self? {
        guard agentWorks(stateKind: stateKind, stateGlyph: stateGlyph, activity: activity, fromKeptCopy: fromKeptCopy)
        else { return nil }
        let kind: Kind
        let since: Date?
        let stale = !macOnline || fromKeptCopy
        var asOf = stale ? dataAt ?? newest(stateAt, activity) : nil
        let turnStart = activity?.turnAt ?? stateAt
        if let current = activity?.current {
            kind = .tool(current.tool, current.summary)
            since = current.startedAt ?? turnStart
        } else if let activity, activity.turnActive {
            // The hub drops `latest` when a new turn starts (`sessionfeed.LiveOf`), so it is this turn's.
            kind = activity.latest.map { .last($0.tool, $0.summary) } ?? .thinking
            since = turnStart
        } else {
            // No live line (an older hub, no chat read yet), or a kept copy's "no turn" the hook has overtaken: the
            // hook says the agent works.
            kind = .thinking
            since = stateAt
            // The line comes from the hook, whose `state_at` may be newer than the kept copy's time.
            if stale { asOf = [asOf, stateAt].compactMap(\.self).max() }
        }
        return Self(kind: kind, since: since, stale: stale, asOf: asOf)
    }

    private static func newest(_ stateAt: Date?, _ activity: SessionChat.Activity?) -> Date? {
        [
            stateAt, activity?.turnAt, activity?.current?.startedAt,
            activity?.latest?.completedAt, activity?.latest?.startedAt
        ].compactMap(\.self).max()
    }

    static let thinkingText = "Thinking…"

    /// "Bash · go test", "Thinking…", "Last · Read · main.go"; an empty summary drops its part.
    var text: String {
        switch kind {
        case let .tool(tool, summary): Self.join([tool, summary])
        case .thinking: Self.thinkingText
        case let .last(tool, summary): Self.join(["Last", tool, summary])
        }
    }

    /// "1:05" from `since`; once stale "as of 2 min ago", or nothing without a known time.
    func time(now: Date) -> String? {
        if stale { return asOf.map { "as of \(LastSeen.phrase($0, now: now))" } }
        return since.map { StateLineModel.timer(Int(now.timeIntervalSince($0))) }
    }

    private static func join(_ parts: [String]) -> String {
        parts.filter { !$0.isEmpty }.joined(separator: " · ")
    }
}

/// One line of a fixed (Dynamic Type scaled) height, cut at the tail. The workchat redraws it each second in a
/// `TimelineView` while the session works; once stale it neither counts nor pulses and reads "as of" when the time
/// is known. The dot pulses while live; under Reduce Motion it does not pulse (`SessionDot`).
struct WorkchatLiveLineRow: View {
    let model: WorkchatLiveLineModel
    let now: Date

    @ScaledMetric(relativeTo: .caption) private var height = Self.baseHeight

    var body: some View {
        let live = !model.stale
        HStack(spacing: Spacing.small) {
            SessionDot(tone: live ? .green : .secondary, isRing: false, pulses: live)
            Text(model.text)
                .lineLimit(1)
                .truncationMode(.tail)
            Spacer(minLength: Spacing.small)
            if let time = model.time(now: now) {
                Text(time).monospacedDigit().lineLimit(1).layoutPriority(1)
            }
        }
        .font(TypeScale.meta)
        .foregroundStyle(.secondary)
        .frame(height: height)
        .padding(.horizontal, Spacing.large)
        // Alone at the foot (no composer), it covers the feed scrolling under it, as the composer bar does.
        .background(Color(.systemBackground), ignoresSafeAreaEdges: .bottom)
        .accessibilityElement(children: .combine)
    }

    static let baseHeight: CGFloat = 22
}
