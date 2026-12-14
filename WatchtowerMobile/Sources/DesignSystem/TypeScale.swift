import SwiftUI

/// The Mac's type roles at iPhone sizes (design pass spec §2.8); everything
/// else uses system styles directly. Monospaced is only for counts, times,
/// keys and code; only `capsHeader` is uppercase. Meta lines use `.caption`, because
/// `.caption2` is too small for a whole line on a phone; `.caption2` stays
/// for badges and pills.
enum TypeScale {
    /// Detail headers: target, ask, event.
    static let screenTitle = Font.title3.weight(.semibold)
    /// Session title, Saved recording.
    static let pageTitle = Font.title2.weight(.semibold)
    /// A system `List` section label, never uppercase.
    static let sectionHeader = Font.footnote.weight(.semibold)
    /// The caps section header of a scroll view (mockups' `.sec`, the
    /// Desktop Home's zone titles): uppercased with `Tracking.caps`.
    static let capsHeader = Font.caption2.weight(.semibold)
    /// A tab root's section header (three tabs spec §4): 20 pt bold, sentence case.
    static let titleHeader = Font.title3.weight(.bold)
    /// The count pill after a tab root's section header: 13 pt bold.
    static let titleBadge = Font.footnote.weight(.bold)
    /// A board lane's title (mockup 5's `.lane`), sentence case.
    static let laneHeader = Font.footnote.weight(.semibold)
    /// A flat row's title, a card's body text.
    static let rowTitle = Font.callout
    /// Workbench name, next-meeting title.
    static let rowEmphasis = Font.callout.weight(.semibold)
    /// Meta lines and captions.
    static let meta = Font.caption
    /// An ask's kind word, the REC mark.
    static let kind = Font.caption.weight(.semibold)
    static let badge = Font.caption2.weight(.semibold)
    static let pill = Font.caption2.weight(.medium)
    /// Times, ages, counts and percentages.
    static let time = Font.caption.monospacedDigit()
    /// Branch names and document paths only.
    static let code = Font.caption.monospaced()
}
