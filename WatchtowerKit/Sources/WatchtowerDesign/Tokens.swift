import SwiftUI
#if canImport(AppKit)
import AppKit
#elseif canImport(UIKit)
import UIKit
#endif

/// The Desktop style guide's scale tokens (spec §1–§4), one copy for the
/// Desktop's DesignKit (which re-exports this module) and the phone's
/// DesignSystem. Views take their spacing, radii, fills and strokes from
/// here instead of literals.

/// Padding and stack spacing steps.
public enum Spacing {
    public static let tight: CGFloat = 2
    public static let small: CGFloat = 4
    public static let compact: CGFloat = 6
    public static let regular: CGFloat = 8
    public static let cozy: CGFloat = 10
    public static let medium: CGFloat = 12
    public static let large: CGFloat = 16
    public static let page: CGFloat = 20
    public static let wide: CGFloat = 24
    public static let hero: CGFloat = 40
}

/// Corner radii.
public enum Radius {
    public static let mark: CGFloat = 4
    public static let control: CGFloat = 6
    public static let row: CGFloat = 8
    public static let container: CGFloat = 10
    public static let bubble: CGFloat = 16
    public static let pill: CGFloat = 18
}

/// Neutral and accent fills for rest, card, hover, selected and on states.
public enum Fill {
    public static let restOpacity = 0.04
    public static let cardOpacity = 0.06
    public static let hoverOpacity = 0.07
    public static let selectedOpacity = 0.12
    public static let onOpacity = 0.20

    public static let rest = Color.primary.opacity(restOpacity)
    public static let card = Color.primary.opacity(cardOpacity)
    public static let hover = Color.primary.opacity(hoverOpacity)
    public static let selected = Color.accentColor.opacity(selectedOpacity)
    public static let on = Color.accentColor.opacity(onOpacity)
}

/// A tinted chip: the tone at `fillOpacity` behind a `strokeOpacity` outline.
public enum ChipTint {
    public static let fillOpacity = 0.14
    public static let strokeOpacity = 0.3
    public static let strokeWidth: CGFloat = 0.5
}

/// Line widths and the hairline colour.
public enum Stroke {
    public static let hairline: CGFloat = 0.5
    public static let selection: CGFloat = 1.5

    /// The system separator colour of the platform.
    public static var hairlineColor: Color {
        #if canImport(AppKit)
        Color(nsColor: .separatorColor)
        #else
        Color(uiColor: .separator)
        #endif
    }
}

/// Pane widths: a side list beside its detail in a split (the spec
/// review's chapters), and a narrow centred page (a status or empty page).
public enum PaneWidth {
    public static let sideListMin: CGFloat = 170
    public static let sideListIdeal: CGFloat = 220
    public static let sideListMax: CGFloat = 360
    public static let detailMin: CGFloat = 260
    public static let narrowPage: CGFloat = 420
    /// The least width of a card in an adaptive grid (the Connections overview).
    public static let gridCardMin: CGFloat = 240
    /// A quiet notice column centred in a feed (the Workchat's agent-finished row).
    public static let noticeColumn: CGFloat = 480
    /// A picker sheet: a search field over a list (the Targets tab's Move to…).
    public static let pickerSheet: CGFloat = 440
}

/// The Workbench session strip's buttons: one width for all of them, so the
/// group stays as wide when Watchman takes a session and its button covers
/// the places of two (spec 2026-12-09-watchman-mode §4).
public enum StripButton {
    public static let width: CGFloat = 104
    /// Two buttons and the strip's spacing between them.
    public static let doubleWidth = width * 2 + Spacing.regular
    /// An icon-only button, in the strip of a split pane.
    public static let iconWidth: CGFloat = 28
    /// An icon-only button, a full one and the spacing between them.
    public static let iconDoubleWidth = iconWidth + Spacing.regular + width
}

/// A column list's layout (the Clean Up screen's): its rows' and inline
/// lines' least height, its fixed columns' widths and an inline progress
/// bar's width.
public enum ListLayout {
    public static let rowMinHeight: CGFloat = 28
    /// A one-line strip above a list: a progress or status line.
    public static let lineMinHeight: CGFloat = 22
    /// A checkbox or mark column.
    public static let markColumn: CGFloat = 26
    /// A right-aligned number: a size.
    public static let numberColumn: CGFloat = 84
    /// A short date or age: "3 days ago".
    public static let dateColumn: CGFloat = 104
    /// A short text: an owner, a state chip.
    public static let textColumn: CGFloat = 190
    public static let progressBar: CGFloat = 160
    /// A picker sheet's list (the Targets tab's Move to…).
    public static let pickerListHeight: CGFloat = 300
    /// The deepest level a tree list indents; deeper rows stay at it, each
    /// level `Spacing.large` in.
    public static let maxIndentLevels = 6
}

/// Glyph sizes for state dots, chevrons, headers, composer buttons and icon tiles.
public enum IconSize {
    /// A panel row's state dot (the sessions panel, the Chats panel).
    public static let stateDot: CGFloat = 7
    public static let chevron: CGFloat = 8
    public static let header: CGFloat = 14
    public static let composer: CGFloat = 16
    public static let composerLarge: CGFloat = 24
    /// An icon on a soft square tile (Home's Learn cards).
    public static let tile: CGFloat = 26
}

/// Letter spacing, in points.
public enum Tracking {
    /// Small uppercase labels: Home's zone titles.
    public static let caps: CGFloat = 0.6
}

/// The app's two standard animations.
public enum Motion {
    public static let toggle = Animation.snappy(duration: 0.15)
    public static let panel = Animation.easeInOut(duration: 0.2)
}

/// The soft shadow under floating elements.
public enum FloatingShadow {
    public static let color = Color.black.opacity(0.2)
    public static let radius: CGFloat = 3
    public static let y: CGFloat = 1
}
