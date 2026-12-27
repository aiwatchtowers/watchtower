import AppKit
import ChatUI
import os
import SwiftTerm
import SwiftUI
import WatchtowerCore

/// The embedded terminal's colours, harmonised with the app's dark system
/// palette. Pinned to dark whatever the app appearance: Claude Code runs in
/// the terminal with its dark theme and emits truecolor text a light
/// background would make unreadable.
enum TerminalPalette {
    /// The Projects workspace's backdrop (`NSColor.detailBackground`) as the
    /// dark appearance resolves it, in concrete sRGB (SwiftTerm would capture
    /// a dynamic colour once anyway); #1e1e1e, the macOS 14+ value, only if
    /// that resolution fails. The terminal's default background: OSC 11
    /// reports it, and per-cell reverse video and the text under the block
    /// cursor draw in it.
    static let background: NSColor = {
        var resolved = srgb(0x1E1E1E)
        NSAppearance(named: .darkAqua)?.performAsCurrentDrawingAppearance {
            if let color = NSColor.detailBackground.usingColorSpace(.sRGB) { resolved = color }
        }
        return resolved
    }()

    /// Under a dark appearance the default background is fully transparent:
    /// the Projects workspace's `detailBackground()` shows through, so the
    /// terminal is one surface with the page header above it and the
    /// selected session tab beside it, whatever colour the running SDK
    /// resolves that backdrop to. Under a light appearance it is the opaque
    /// dark `background`, a dark block in the light workspace.
    ///
    /// Known SwiftTerm limits at opacity 0 (its internal code reads the raw
    /// background): whole-screen reverse video (DECSCNM, a visual bell) draws
    /// default text invisible, and IME marked text gets no backing.
    static func backgroundOpacity(for appearance: NSAppearance) -> CGFloat {
        appearance.bestMatch(from: [.aqua, .darkAqua]) == .darkAqua ? 0 : 1
    }

    static let foreground = srgb(0xE5E5EA)
    static let caret = srgb(0x0A84FF)
    static let selectionBackground = srgb(0x0A84FF, alpha: 0.35)
    static let selectionForeground = srgb(0xFFFFFF)

    /// The 16 ANSI colours (black, red, green, yellow, blue, magenta, cyan,
    /// white, then the bright row): Apple's dark system colours, as hex
    /// because `NSColor.system*` resolves to different values across macOS
    /// releases. Blue is #409cff in both rows: #0a84ff misses 4.5:1 contrast
    /// on the workspace backdrop.
    static let ansi: [SwiftTerm.Color] = [
        0x1C1C1E, 0xFF453A, 0x30D158, 0xFFD60A, 0x409CFF, 0xBF5AF2, 0x64D2FF, 0xD1D1D6,
        0x8E8E93, 0xFF6961, 0x5DE07F, 0xFFE066, 0x409CFF, 0xDA8FFF, 0x8AE0FF, 0xFFFFFF
    ].map { (rgb: UInt32) in
        let (red, green, blue) = channels(rgb)
        return SwiftTerm.Color(red8: red, green8: green, blue8: blue)
    }

    private static func srgb(_ rgb: UInt32, alpha: CGFloat = 1) -> NSColor {
        let (red, green, blue) = channels(rgb)
        return NSColor(srgbRed: CGFloat(red) / 255, green: CGFloat(green) / 255, blue: CGFloat(blue) / 255, alpha: alpha)
    }

    private static func channels(_ rgb: UInt32) -> (UInt16, UInt16, UInt16) {
        (UInt16(rgb >> 16 & 0xFF), UInt16(rgb >> 8 & 0xFF), UInt16(rgb & 0xFF))
    }
}

/// The terminal view's `terminalDelegate`: everything goes to the view as
/// SwiftTerm set it up, except an OSC 52 clipboard **read** (`ESC ] 52 ; c ; ?`),
/// which gets nothing — so output printed in the terminal (a `cat` of a repo
/// file, a tool's stdout) cannot read the owner's clipboard back into the
/// pty. OSC 52 **write** still reaches the view: copying from Claude Code,
/// vim or tmux keeps working. SwiftTerm's `clipboardRead` is public, not
/// open, so it cannot be overridden in the subclass.
///
/// The kitty clipboard protocol (OSC 5522, SwiftTerm 1.99) is a second way to
/// the same pasteboard: it is refused whole, reads and writes.
///
/// Forwards every other `TerminalViewDelegate` requirement of SwiftTerm
/// 1.99.6 (`TerminalClipboardReadGuardTests` pins each one). A requirement a
/// later SwiftTerm adds with a default implementation compiles without a
/// forward here — add it on a SwiftTerm bump.
@MainActor
final class TerminalClipboardReadGuard: TerminalViewDelegate {
    /// The view itself in the app; a spy in tests.
    private unowned let view: any TerminalViewDelegate
    /// Called after `sizeChanged` went to the view, whose own method is not
    /// open to override: during a live window resize SwiftTerm resizes the
    /// grid after `setFrameSize` returned.
    private let onSizeChanged: (() -> Void)?

    init(view: any TerminalViewDelegate, onSizeChanged: (() -> Void)? = nil) {
        self.view = view
        self.onSizeChanged = onSizeChanged
    }

    func clipboardRead(source: TerminalView) -> Data? { nil }

    func clipboardCopy(source: TerminalView, content: Data) {
        view.clipboardCopy(source: source, content: content)
    }

    func kittyClipboardCapabilities(source: TerminalView) -> KittyClipboardCapabilities { [] }

    // `nil` and `.unsupported` are no refusal: SwiftTerm then goes to the
    // platform pasteboard itself.
    func kittyClipboardAvailableMimeTypes(source: TerminalView, location: KittyClipboardLocation) -> [String]? { [] }

    func kittyClipboardRead(
        source: TerminalView, location: KittyClipboardLocation, mimeType: String
    ) -> KittyClipboardReadResult? { .denied }

    func kittyClipboardWrite(
        source: TerminalView, location: KittyClipboardLocation, content: KittyClipboardWriteContent
    ) -> KittyClipboardWriteResult { .denied }

    func kittyClipboardRequestPermission(
        source: TerminalView, request: KittyClipboardPermissionRequest
    ) -> KittyClipboardPermissionResult { .deny }

    func sizeChanged(source: TerminalView, newCols: Int, newRows: Int) {
        view.sizeChanged(source: source, newCols: newCols, newRows: newRows)
        onSizeChanged?()
    }

    func setTerminalTitle(source: TerminalView, title: String) {
        view.setTerminalTitle(source: source, title: title)
    }

    func hostCurrentDirectoryUpdate(source: TerminalView, directory: String?) {
        view.hostCurrentDirectoryUpdate(source: source, directory: directory)
    }

    func send(source: TerminalView, data: ArraySlice<UInt8>) {
        view.send(source: source, data: data)
    }

    func scrolled(source: TerminalView, position: Double) {
        view.scrolled(source: source, position: position)
    }

    func requestOpenLink(source: TerminalView, request: TerminalLinkRequest) {
        view.requestOpenLink(source: source, request: request)
    }

    func bell(source: TerminalView) {
        view.bell(source: source)
    }

    func bell(source: TerminalView, style: BellStyle) {
        view.bell(source: source, style: style)
    }

    func iTermContent(source: TerminalView, content: ArraySlice<UInt8>) {
        view.iTermContent(source: source, content: content)
    }

    func rangeChanged(source: TerminalView, startY: Int, endY: Int) {
        view.rangeChanged(source: source, startY: startY, endY: endY)
    }

    func programStatusChanged(source: TerminalView, records: [TerminalProgramStatus]) {
        view.programStatusChanged(source: source, records: records)
    }

    func selectionFinished(source: TerminalView) {
        view.selectionFinished(source: source)
    }

    func progressReport(source: TerminalView, report: Terminal.ProgressReport) {
        view.progressReport(source: source, report: report)
    }

    func notification(source: TerminalView, title: String, body: String) {
        view.notification(source: source, title: title, body: body)
    }
}

/// Whether the terminal's own replies are dropped, read on whatever thread
/// parses the output. `epoch` changes each time dropping starts: a reply
/// decided before that and still on its way to the main thread belongs to the
/// run's earlier attachment and is dropped too.
struct TerminalReplyGate {
    var drops = false {
        didSet { if drops, !oldValue { epoch += 1 } }
    }
    private(set) var epoch = 0
}

/// A terminal view in `TerminalPalette`'s colours.
///
/// Not a `LocalProcessTerminalView`: that class (SwiftTerm 1.99) writes the
/// owner's keys straight to its own process, past `send(source:data:)`. The
/// process here is the session host's, or the sign-in session's.
final class PalettedTerminalView: TerminalView, TerminalViewDelegate {
    /// The view's `terminalDelegate` (held here: that property is weak).
    private var clipboardGuard: TerminalClipboardReadGuard?

    override init(frame: CGRect) {
        super.init(frame: frame)
        // OSC 52 read off (board #564): printed output must not read the
        // clipboard back into the pty. OSC 52 write stays on.
        let delegateGuard = TerminalClipboardReadGuard(view: self) { [weak self] in self?.reportHostSizeIfChanged() }
        clipboardGuard = delegateGuard
        terminalDelegate = delegateGuard
        installColors(TerminalPalette.ansi)
        nativeForegroundColor = TerminalPalette.foreground
        caretColor = TerminalPalette.caret
        // Explicit and opaque: by default the character under the block
        // cursor draws in the (possibly transparent) default background.
        caretTextColor = TerminalPalette.background
        selectedTextBackgroundColor = TerminalPalette.selectionBackground
        selectedTextForegroundColor = TerminalPalette.selectionForeground
        applyBackground()
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) is not used")
    }

    override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        applyBackground()
    }

    /// Its window's key and occlusion observers; `viewDidMoveToWindow` (Metal and focus) is in PalettedTerminalView+Metal.swift.
    var windowFocusObservers: NotificationObservers?
    /// A Metal frame was asked for while the view could not draw one (no
    /// window, empty bounds); paid by `requestMetalFrame` when it can (#2554).
    var metalFrameOwed = false
    /// Metal started once for this view; off again later means SwiftTerm
    /// itself fell back to Core Graphics.
    var metalStarted = false

    // MARK: Owner input (board #364)

    /// `TerminalSessionProcess.onOwnerInput`.
    var onOwnerInput: (([UInt8]) -> Void)?
    /// `TerminalSessionProcess.onOwnerFocus`.
    var onOwnerFocus: (() -> Void)?
    /// Set while bytes that are not the owner's pass through `send(source:data:)`.
    private var forwardingAppInput = false

    /// The app's own bytes (`TerminalSessionProcess.sendInput`), through
    /// SwiftTerm's input path but not counted as the owner's.
    func sendAppInput(_ bytes: [UInt8]) {
        forwardingAppInput = true
        defer { forwardingAppInput = false }
        send(data: bytes[...])
    }

    /// The terminal's own replies reach the process through here, then
    /// `send(source:data:)`: focus reports, device attributes and mouse
    /// reports — so an owner's click in a mouse-reporting program is
    /// deliberately not counted as input; only keystrokes and pastes are.
    ///
    /// SwiftTerm calls this on the thread that parses, with the terminal
    /// locked, and delivers on a later main-queue turn. So whether the reply
    /// is dropped is decided here, not at delivery: a replay's reply would
    /// otherwise arrive after `dropsTerminalReplies` went off, and any reply
    /// would be taken for the owner's input.
    ///
    /// An owner's paste comes this way too, on the main thread inside
    /// `paste(_:)`: those bytes are kept for it.
    override nonisolated func send(source: Terminal, data: ArraySlice<UInt8>) {
        let pasted = Thread.isMainThread && MainActor.assumeIsolated {
            guard ownerPaste != nil else { return false }
            ownerPaste?.append(contentsOf: data)
            return true
        }
        guard !pasted else { return }
        let gate = replyGate.withLock { $0 }
        guard !gate.drops else { return }
        let bytes = Array(data)
        DispatchQueue.main.async { [weak self] in self?.deliverReply(bytes, epoch: gate.epoch) }
    }

    /// The bytes of the owner's paste in progress; nil outside `paste(_:)`.
    private var ownerPaste: [UInt8]?

    /// The owner's paste. SwiftTerm 1.99 sends it down the path of the
    /// terminal's replies, with the terminal locked, so the bytes are
    /// collected there and sent here as the owner's, before the next key.
    override func paste(_ sender: Any) {
        ownerPaste = []
        super.paste(sender)
        let bytes = ownerPaste ?? []
        ownerPaste = nil
        guard !bytes.isEmpty else { return }
        terminalDelegate?.send(source: self, data: bytes[...])
    }

    private func deliverReply(_ bytes: [UInt8], epoch: Int) {
        guard replyGate.withLock({ $0.epoch }) == epoch else { return }
        forwardingAppInput = true
        defer { forwardingAppInput = false }
        terminalDelegate?.send(source: self, data: bytes[...])
    }

    /// Every byte for the process: keystrokes and pastes are the owner's.
    /// A hosted session's bytes go to the session host instead, marked
    /// whether they are the owner's (the host counts only those as a draft).
    func send(source: TerminalView, data: ArraySlice<UInt8>) {
        let owner = !forwardingAppInput
        if owner { onOwnerInput?(Array(data)) }
        hostInput?(Array(data), owner)
    }

    // MARK: The other `TerminalViewDelegate` requirements

    func sizeChanged(source: TerminalView, newCols: Int, newRows: Int) {}
    func setTerminalTitle(source: TerminalView, title: String) {}
    func hostCurrentDirectoryUpdate(source: TerminalView, directory: String?) {}
    func scrolled(source: TerminalView, position: Double) {}
    func rangeChanged(source: TerminalView, startY: Int, endY: Int) {}

    /// OSC 52 write.
    func clipboardCopy(source: TerminalView, content: Data) {
        guard let text = String(bytes: content, encoding: .utf8) else { return }
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(text, forType: .string)
    }

    // MARK: Session host (board #496)

    /// Where the bytes for the process go: the session host, or the sign-in
    /// session's own process. `owner` is false for the terminal's own
    /// replies and the app's input (`forwardingAppInput`).
    var hostInput: ((_ bytes: [UInt8], _ owner: Bool) -> Void)?
    /// Set for a hosted session: the terminal's new columns and rows.
    var hostResize: ((_ cols: Int, _ rows: Int) -> Void)?
    /// While set, the terminal's own replies (`send(source: Terminal, …)`)
    /// are dropped: a hosted session's replay re-runs old queries.
    var dropsTerminalReplies: Bool {
        get { replyGate.withLock { $0.drops } }
        set { replyGate.withLock { $0.drops = newValue } }
    }
    nonisolated private let replyGate = OSAllocatedUnfairLock(initialState: TerminalReplyGate())
    /// The size last reported through `hostResize`.
    private var hostSize: (cols: Int, rows: Int)?

    /// The grid's new size is read here, after SwiftTerm resized it. In a
    /// live window resize it resizes later: the delegate guard reports then.
    override func setFrameSize(_ newSize: NSSize) {
        let oldSize = bounds.size
        super.setFrameSize(newSize)
        requestMetalFrameAfterResize(from: oldSize)
        reportHostSizeIfChanged()
    }

    private func reportHostSizeIfChanged() {
        guard hostResize != nil else { return }
        let size = terminalDimensions
        if let hostSize, hostSize.cols == size.cols, hostSize.rows == size.rows { return }
        reportHostSize()
    }

    /// Reports the current size through `hostResize`, changed or not (an
    /// attach: the host nudges the child to redraw).
    func reportHostSize() {
        let size = terminalDimensions
        hostSize = (size.cols, size.rows)
        hostResize?(size.cols, size.rows)
    }

    // MARK: path:line links (spec 2026-10-02 §9.5)

    /// The folder `path:line` links resolve in, asked at each click (the
    /// session's code root); nil = SwiftTerm's own handling (a standalone
    /// terminal).
    private var pathLinkFolderSource: (() -> String)?
    /// The last folder asked and its path with symlinks resolved, read once
    /// per folder: `TerminalPathLinks` refuses outside paths without
    /// touching the disk (ruling R53).
    private var pathLinkFolderCache: (folder: String, realPath: String?)?
    private var openPathLink: ((TerminalPathLinks.Location) -> Void)?
    private var openedLinkThisClick = false
    /// The link under the pointer and what it does, while the pointer stays
    /// on it: SwiftTerm asks on every pointer update, and resolving a path
    /// reads the disk. A click resolves the link again.
    private var hoveredLink: (link: String, folder: String?, action: TerminalPathLinks.LinkAction)?
    /// Whether the last pointer update was over a link.
    private var pointerWasOverLink = false

    func setPathLinks(folder: @escaping () -> String, open: @escaping (TerminalPathLinks.Location) -> Void) {
        pathLinkFolderSource = folder
        pathLinkFolderCache = nil
        openPathLink = open
    }

    /// The folder links resolve in now, with its real path.
    private func pathLinkFolder() -> (folder: String, realPath: String?)? {
        guard let folder = pathLinkFolderSource?() else { return nil }
        if let cache = pathLinkFolderCache, cache.folder == folder { return cache }
        let entry = (folder: folder, realPath: TerminalPathLinks.FileSystem.live.realPath(folder))
        pathLinkFolderCache = entry
        return entry
    }

    /// SwiftTerm's ⌘-click on a link it detected: a file of the folder
    /// opens in Files, a web URL keeps SwiftTerm's handler, anything else
    /// (a path or `file://` outside the folder, a missing file) is no link.
    func requestOpenLink(source: TerminalView, request: TerminalLinkRequest) {
        openedLinkThisClick = true
        let folder = pathLinkFolder()
        switch Self.linkAction(for: request.link, folder: folder?.folder, folderRealPath: folder?.realPath) {
        case let .open(location): openPathLink?(location)
        case .systemHandler: request.openDefault()
        case .none: break
        }
    }

    /// SwiftTerm asks this first on every pointer update, then
    /// `pointerShowsHand` if the pointer is over a link: an update without
    /// the second call means the pointer left the link.
    override func pointerCursor(modifiers: NSEvent.ModifierFlags) -> NSCursor {
        if !pointerWasOverLink { hoveredLink = nil }
        pointerWasOverLink = false
        return super.pointerCursor(modifiers: modifiers)
    }

    /// The hand and the ⌘-hover preview show for what a ⌘-click opens.
    override func pointerShowsHand(overLink link: String, isExplicit: Bool) -> Bool {
        pointerWasOverLink = true
        let folder = pathLinkFolder()
        let action: TerminalPathLinks.LinkAction
        if let hoveredLink, hoveredLink.link == link, hoveredLink.folder == folder?.folder {
            action = hoveredLink.action
        } else {
            action = Self.linkAction(for: link, folder: folder?.folder, folderRealPath: folder?.realPath)
            hoveredLink = (link, folder?.folder, action)
        }
        return switch action {
        case .open: true
        case .systemHandler: super.pointerShowsHand(overLink: link, isExplicit: isExplicit)
        case .none: false
        }
    }

    /// What a ⌘-clicked link does: in a workbench session a file of the
    /// folder opens in Files (`TerminalPathLinks.action`); SwiftTerm's own
    /// handler gets only a URL the app-wide allowlist permits
    /// (`AllowedURLSchemes`: no `smb://`, `x-apple.systempreferences:`, …,
    /// and in a standalone terminal no bare path either).
    static func linkAction(for link: String, folder: String?, folderRealPath: String?) -> TerminalPathLinks.LinkAction {
        if let folder {
            let action = TerminalPathLinks.action(for: link, folder: folder, folderRealPath: folderRealPath)
            guard action == .systemHandler else { return action }
        }
        guard let url = URL(string: link), AllowedURLSchemes.permits(url) else { return .none }
        return .systemHandler
    }

    /// SwiftTerm detects no quoted path with a space (`"a b.txt":1`): a
    /// ⌘-click it left alone is looked up here in the clicked line — the
    /// rows a long path wrapped over joined back. A click on an `ask #N`
    /// opens that ask (board #500) as `OwnerAskTerminalLinks.click` says.
    override func mouseUp(with event: NSEvent) {
        openedLinkThisClick = false
        super.mouseUp(with: event)
        if !openedLinkThisClick, let askID = askLinkID(at: event) {
            clickedAskLink(askID, event: event)
            return
        }
        guard !openedLinkThisClick, event.modifierFlags.contains(.command), event.clickCount == 1, !selectionActive,
              let openPathLink, let cell = cell(at: event),
              let hit = TerminalPathLinks.logicalLine(rows: screenRows(), row: cell.row, column: cell.col),
              let candidate = TerminalPathLinks.candidate(inLine: hit.line, at: hit.column),
              // Asked only for a path under the cursor: the root lookup
              // (and its realpath) is not every ⌘-click's cost.
              let folder = pathLinkFolder(),
              let location = TerminalPathLinks.resolve(candidate, folder: folder.folder, folderRealPath: folder.realPath)
        else { return }
        openPathLink(location)
    }

    // MARK: ask #N links (board #500)

    private var askLinkLookUp: ((Int64) async -> OwnerAsk?)?
    private var openAskLink: ((Int64) -> Void)?
    /// SwiftTerm's `mouseMoved` cannot be overridden from here (it is
    /// `public`, not `open`): a tracking area of our own reports the
    /// pointer to this object instead.
    private lazy var askHoverTracker = AskLinkHoverTracker(view: self)
    private var askHoverTracking: NSTrackingArea?
    /// The link under the pointer, its card shown or being looked up.
    private var askHover = OwnerAskTerminalLinks.Hover()
    private var askCard: NSPopover?
    /// A plain click's open, waiting out a double click.
    private var pendingAskOpen: Task<Void, Never>?

    func setAskLinks(lookUp: @escaping (Int64) async -> OwnerAsk?, open: @escaping (Int64) -> Void) {
        askLinkLookUp = lookUp
        openAskLink = open
        if askHoverTracking == nil {
            let area = NSTrackingArea(rect: .zero, options: [.mouseMoved, .mouseEnteredAndExited, .activeInKeyWindow, .inVisibleRect],
                                      owner: askHoverTracker, userInfo: nil)
            addTrackingArea(area)
            askHoverTracking = area
        }
    }

    /// The `ask #N` at the event's cell, by the number alone (whether it is
    /// this workbench's ask is `askLinkLookUp`'s); nil without ask links.
    private func askLinkID(at event: NSEvent) -> Int64? {
        guard askLinkLookUp != nil, let cell = cell(at: event),
              let hit = TerminalPathLinks.logicalLine(rows: screenRows(), row: cell.row, column: cell.col)
        else { return nil }
        return OwnerAskTerminalLinks.askID(inLine: hit.line, at: hit.column)
    }

    private func clickedAskLink(_ askID: Int64, event: NSEvent) {
        let click = OwnerAskTerminalLinks.click(
            clickCount: event.clickCount, command: event.modifierFlags.contains(.command), selectionActive: selectionActive,
            mouseReporting: currentMouseMode != .off
        )
        switch click {
        case .openNow:
            closeAskCard()
            openAskLink?(askID)
        case .openAfterDoubleClick:
            pendingAskOpen = Task { @MainActor [weak self] in
                try? await Task.sleep(for: .seconds(NSEvent.doubleClickInterval))
                guard !Task.isCancelled, let self else { return }
                self.closeAskCard()
                self.openAskLink?(askID)
            }
        case .ignore:
            break
        }
    }

    /// A second click of a double or triple click cancels the first one's
    /// open; any new click does.
    /// A click also makes this the active session (`onOwnerFocus`):
    /// SwiftTerm's `becomeFirstResponder` is not open to override.
    override func mouseDown(with event: NSEvent) {
        pendingAskOpen?.cancel()
        pendingAskOpen = nil
        if let window, window.firstResponder !== self {
            window.makeFirstResponder(self)
        }
        onOwnerFocus?()
        super.mouseDown(with: event)
    }

    override func viewWillMove(toWindow newWindow: NSWindow?) {
        super.viewWillMove(toWindow: newWindow)
        pendingAskOpen?.cancel()
        pendingAskOpen = nil
        closeAskCard()
    }

    fileprivate func askLinkHovered(_ event: NSEvent) {
        guard let askID = askLinkID(at: event) else {
            closeAskCard()
            return
        }
        guard let askLinkLookUp, let token = askHover.enter(askID) else {
            // Still over the link whose card is up: keep the hand.
            if askCard != nil { NSCursor.pointingHand.set() }
            return
        }
        closeCard()
        let anchor = cellRect(at: event)
        Task { @MainActor [weak self] in
            // A number naming no ask of this workbench shows nothing.
            guard let ask = await askLinkLookUp(askID), let self, self.askHover.isCurrent(token), self.window != nil
            else { return }
            self.showAskCard(ask, at: anchor)
        }
    }

    /// The pointer left the link (or the view its window): no card, no hand.
    fileprivate func closeAskCard() {
        askHover.leave()
        closeCard()
    }

    private func closeCard() {
        guard let askCard else { return }
        askCard.close()
        self.askCard = nil
        NSCursor.iBeam.set()
    }

    private func showAskCard(_ ask: OwnerAsk, at anchor: NSRect) {
        closeCard()
        let popover = NSPopover()
        popover.behavior = .semitransient
        popover.animates = false
        popover.contentViewController = NSHostingController(rootView: OwnerAskLinkCard(ask: ask))
        popover.show(relativeTo: anchor, of: self, preferredEdge: .maxY)
        askCard = popover
        NSCursor.pointingHand.set()
    }

    /// The cell under the pointer, in this view's coordinates (`cell(at:)`'s
    /// grid); a zero rect at the pointer off the grid.
    private func cellRect(at event: NSEvent) -> NSRect {
        guard let cell = cell(at: event), let size = cellSize() else {
            return NSRect(origin: convert(event.locationInWindow, from: nil), size: .zero)
        }
        return NSRect(x: CGFloat(cell.col) * size.width, y: frame.height - CGFloat(cell.row + 1) * size.height,
                      width: size.width, height: size.height)
    }

    /// The visible rows, one character per cell (an empty cell a space, the
    /// cell a wide character spills into `TerminalPathLinks.wideSpill`),
    /// with their soft-wrap marks.
    private func screenRows() -> [TerminalPathLinks.Row] {
        let screen = terminalStateSnapshot()
        return screen.visibleRows.map { row in
            TerminalPathLinks.Row(
                text: Self.cellText(row.text, cellWidths: row.cellWidths, cols: screen.dimensions.cols),
                continuesAbove: row.isWrapped
            )
        }
    }

    /// A snapshot row's text with one character per cell: SwiftTerm leaves
    /// out the cell a wide character spills into and the row's empty end.
    static func cellText(_ text: String, cellWidths: [Int], cols: Int) -> String {
        var characters = text.makeIterator()
        var cells = ""
        for col in 0..<cols {
            if col > 0, cellWidths.indices.contains(col), cellWidths[col] == 0, cellWidths[col - 1] == 2 {
                cells.append(TerminalPathLinks.wideSpill)
            } else {
                cells.append(characters.next() ?? " ")
            }
        }
        return cells
    }

    /// The visible row and column under the pointer, by SwiftTerm's own
    /// cell size (the font's "W" advance on the pixel grid; the optimal
    /// frame's height over the rows).
    private func cell(at event: NSEvent) -> (row: Int, col: Int)? {
        let grid = terminalDimensions
        guard grid.cols > 0, let size = cellSize() else { return nil }
        let point = convert(event.locationInWindow, from: nil)
        let row = Int((frame.height - point.y) / size.height)
        let col = Int(point.x / size.width)
        guard (0..<grid.rows).contains(row), (0..<grid.cols).contains(col) else { return nil }
        return (row, col)
    }

    /// One cell's size; nil before the terminal has rows.
    private func cellSize() -> NSSize? {
        let rows = terminalDimensions.rows
        guard rows > 0 else { return nil }
        let scale = window?.backingScaleFactor ?? 2
        let advance = font.advancement(forGlyph: font.glyph(withName: "W")).width
        let cellHeight = getOptimalFrameSize().height / CGFloat(rows)
        guard cellHeight > 0 else { return nil }
        return NSSize(width: max(1, (advance * scale).rounded() / scale), height: cellHeight)
    }

    /// SwiftTerm's ⌘-hover link preview is the one text field it adds; it
    /// draws its text in the default background, invisible at opacity 0.
    override func didAddSubview(_ subview: NSView) {
        super.didAddSubview(subview)
        (subview as? NSTextField)?.textColor = TerminalPalette.background
        liftOverlaysIfMetalView(subview)
    }

    /// Through `backgroundOpacity`, not a bare `nativeBackgroundColor`: its
    /// setter also flushes SwiftTerm's colour cache, so text already drawn
    /// does not keep the previous background. Either setter repaints the
    /// layer the host's margin mirrors — an appearance change re-applies the
    /// palette background over any OSC 11 colour the program set.
    private func applyBackground() {
        nativeBackgroundColor = TerminalPalette.background
        backgroundOpacity = TerminalPalette.backgroundOpacity(for: effectiveAppearance)
        keepLayerBackgroundUnderMetal()
    }
}

/// The owner of `PalettedTerminalView`'s ask-link tracking area: moves over
/// the terminal show an `ask #N`'s card, leaving it closes the card.
@MainActor
private final class AskLinkHoverTracker: NSResponder {
    private weak var view: PalettedTerminalView?

    init(view: PalettedTerminalView) {
        self.view = view
        super.init()
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) is not used")
    }

    override func mouseMoved(with event: NSEvent) { view?.askLinkHovered(event) }
    override func mouseExited(with event: NSEvent) { view?.closeAskCard() }
}
