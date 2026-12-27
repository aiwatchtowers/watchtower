import SwiftUI
// The scale tokens (`Spacing`, `Radius`, `Fill`, `ChipTint`, `Stroke`,
// `IconSize`, `Tracking`, `Motion`) and `Tone` come from the Kit's
// `WatchtowerDesign`, the one copy the Desktop's DesignKit reads too;
// re-exported here so every file of the app sees them. Only the phone's own
// additions live in this folder.
@_exported import WatchtowerDesign

/// A flat row's padding, and the `listRowInsets` around a card placed in a
/// `List`.
enum RowInsets {
    static let flat = EdgeInsets(top: 8, leading: 16, bottom: 8, trailing: 16)
    static let card = EdgeInsets(top: 6, leading: 16, bottom: 6, trailing: 16)
}

/// The phone's own sizes, beside the shared tokens: the touch target and
/// the few fixed marks the mockups (`docs/design/mobile/mockups.html`) draw.
/// Parts read these instead of numbers.
enum PhoneMetrics {
    /// The smallest touch target (HIG).
    static let minTouch: CGFloat = 44
    /// A row's icon column and its state mark (mockup `.dot`).
    static let iconColumn: CGFloat = 20
    /// A progress step's icon column.
    static let stepColumn: CGFloat = 22
    /// A session's live dot (mockup `.dot.sm`).
    static let sessionDot: CGFloat = 10
    /// The state mark beside a state line (mockup 4).
    static let stateMark: CGFloat = 16
    /// The Mac chip's dot (mockup `.macchip i`).
    static let macDot: CGFloat = 7
    /// The priority dot of a meta line or chip.
    static let priorityDot: CGFloat = 6
    /// A bar's primary button (mockup `.primarybar .btn`).
    static let barButton: CGFloat = 46
    /// The small settings switch (mockup `.sw`).
    static let switchSize = CGSize(width: 42, height: 25)
    /// The app icon on Welcome.
    static let appIcon: CGFloat = 72
    /// A large status symbol on a full-screen outcome.
    static let outcomeSymbol: CGFloat = 48
    /// A thin progress bar.
    static let progressBar: CGFloat = 4
    /// The report's segmented bar (mockup 13 `.seg3`).
    static let segmentBar: CGFloat = 6
    /// A timeline row's time column and its dot (mockup 13 `.tl`).
    static let timeColumn: CGFloat = 48
    static let timelineDot: CGFloat = 8
    /// A centred message's one button (iPhone chat mockups 1b, 1e, 1h).
    static let gateButton: CGFloat = 240
    /// The Tune sheet's proposals strip: it scrolls past this height, so the feed keeps its room.
    static let tuneProposals: CGFloat = 240
    /// A loading bar where a row will be (iPhone chat mockup 1c `.skel`).
    static let skeletonBar: CGFloat = 11
    /// An image tile in an owner's chat bubble (iPhone chat mockup 2b `.thumb`).
    static let chatThumb: CGFloat = 44
    /// An artifact card's icon (iPhone chat mockup 2d `.art .ico`).
    static let chatArtifactIcon: CGFloat = 28
    /// The round + left of a text field (phone images mockups `.plus`).
    static let addButton: CGFloat = 34
    /// The Watchman shield of a list row and the screen's header, and over a chat message.
    static let watchmanAvatar: CGFloat = 30
    static let watchmanMessageAvatar: CGFloat = 26
    /// A staged image above a workbench field (phone images mockups `.th`).
    static let stagedImage: CGFloat = 64
    /// The narrowest tab that draws its list as an overlay over the opened item (iPhone Duo spec §1): the Duo's
    /// inner display in portrait (669 pt). Below it the tab is one stack, as on every other iPhone.
    static let overlayMinWidth: CGFloat = 600
    /// The narrowest tab that draws the list and the opened item side by side: the Duo's inner display in
    /// landscape (951 pt).
    static let columnsMinWidth: CGFloat = 900
    /// The list column's width, beside the opened item or over it.
    static let listColumn: CGFloat = 340
    /// A chat's widest readable column on a wide display.
    static let readableColumn: CGFloat = 560
}

/// The phone's view opacities: a closed card, a line not yet taken, a
/// pressed button. View dimming only; colour fills take `Fill`/`ChipTint`.
enum PhoneOpacity {
    /// A closed board card (the Desktop's 0.6).
    static let dimmed = 0.6
    /// An owner line still queued or waiting for the Mac (mockup `.queued`).
    static let pending = 0.75
    /// A live bar of the recorder's waveform.
    static let waveform = 0.85
    /// A button under the finger.
    static let pressed = 0.8
    /// A row whose press is on its way (mobile Inbox mockup §2).
    static let busy = 0.45
    /// A button the phone does not press ("On your Mac").
    static let disabled = 0.5
    /// The white of a file tile or pill on the owner's accent bubble (iPhone chat mockup 2b).
    static let thumbTint = 0.22
    /// The dimmed opened item under a tab's list overlay (iPhone Duo spec §1).
    static let backdrop = 0.3
}
