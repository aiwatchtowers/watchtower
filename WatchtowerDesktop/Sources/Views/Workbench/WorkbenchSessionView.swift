import AppKit
import DesignKit
import SwiftUI
import WatchtowerCore
import WebKit

/// A session pane of a project page (spec §3): one `terminal_sessions` row
/// from `AppState.terminalCenter`, which owns the process — this view never
/// does. Not running (an app restart) → a button that resumes it.
/// The project's session errors show once, on the page (`WorkbenchPageView`).
struct WorkbenchSessionView: View {
    let projectID: Int64
    let sessionID: Int64
    @Environment(AppState.self) private var appState
    @Environment(\.askDrawerRoom) private var drawerRoom

    var body: some View {
        if let vm = appState.workbenchesViewModel {
            // The drawer opens beside the terminal of the session that filed
            // the ask (spec 2026-10-03 Part 8); the banner points at it.
            let drawerAsk = vm.asks.drawerAsk(projectID: projectID).flatMap { $0.sessionID == sessionID ? $0 : nil }
            let waiting = vm.asks.stack(projectID: projectID).asks.filter { $0.sessionID == sessionID }
            let notices = vm.asks.quickNotices(projectID: projectID).filter { $0.ask.sessionID == sessionID }
            let closedList = vm.asks.drawerClosedList(projectID: projectID).flatMap { $0.sessionID == sessionID ? $0 : nil }
            OwnerAskDrawerHost(vm: vm, ask: drawerAsk, closedList: closedList, browser: vm.browserPanel(sessionID, projectID: projectID),
                               standsAside: vm.drawsDrawerInSplit(projectID: projectID)) {
                VStack(spacing: 0) {
                    if drawerAsk == nil, closedList == nil, !waiting.isEmpty || !notices.isEmpty {
                        OwnerAskBanner(asks: waiting, notices: notices, vm: vm)
                        Divider()
                    }
                    pane
                }
            }
            // Where a new ask may open by itself (board #364). Keyed by the
            // session too: SwiftUI may reuse this view for another session.
            .onGeometryChange(for: PaneRoom.self, of: { [sessionID, drawerRoom] in
                PaneRoom(sessionID: sessionID, fits: drawerRoom.fits(paneWidth: $0.size.width))
            }, action: { room in
                vm.sessionPaneMeasured(room.sessionID, projectID: projectID, fits: room.fits)
            })
            .onDisappear { vm.sessionPaneLeft(.session(sessionID), projectID: projectID) }
        } else {
            pane
        }
    }

    /// What the pane last measured, for `sessionPaneMeasured`.
    private struct PaneRoom: Equatable {
        let sessionID: Int64
        let fits: Bool
    }

    private var pane: some View {
        let vm = appState.workbenchesViewModel
        let session = vm?.session(sessionID, projectID: projectID)
        let obscured = vm?.isObscured(sessionID: sessionID, projectID: projectID) ?? false
        return TerminalSessionPane(session: session, error: nil, obscured: obscured) {
            VStack(spacing: 8) {
                if let session, vm?.preparingSessions.contains(session.id) == true {
                    ProgressView().controlSize(.small)
                    Text("Starting…").foregroundStyle(.secondary)
                } else if let session {
                    Text(session.kind.unsupportedMessage ?? "\(session.title) is not running.")
                        .foregroundStyle(.secondary)
                    if let label = TerminalSessionPolicy.reopenLabel(session) {
                        Button(label) {
                            Task { await vm?.open(session, placement: .inPlace) }
                        }
                    }
                } else if vm?.sessionErrors[projectID] == nil {
                    ProgressView().controlSize(.small)
                } else {
                    Button("Try Again") { Task { await vm?.loadSessions(projectID: projectID) } }
                }
            }
        }
        // A layout restored before any list load names a row not read yet.
        .task(id: sessionID) {
            if vm?.session(sessionID, projectID: projectID) == nil { await vm?.loadSessions(projectID: projectID) }
        }
    }
}

/// A standalone terminal (no project, spec §3): always the whole page,
/// single pane, under a slim header — its folder, Rename and Delete
/// (the title is in the Workbench tab's title row). No install badge or board: nothing of a project.
struct StandaloneTerminalView: View {
    let session: TerminalSession
    /// The panel's row actions: Rename and Delete open the page's own sheet
    /// and confirmation (`sessionActionDialogs`).
    let actions: SessionRowActions
    @Environment(AppState.self) private var appState

    var body: some View {
        let vm = appState.workbenchesViewModel
        VStack(spacing: 0) {
            header
            Divider()
            TerminalSessionPane(session: session, error: vm?.standaloneSessionError) {
                VStack(spacing: 8) {
                    Text("\(session.title) is not running.")
                        .foregroundStyle(.secondary)
                    Button("Start") {
                        Task { await vm?.open(session) }
                    }
                }
            }
        }
    }

    private var header: some View {
        HStack(spacing: 12) {
            Button {
                NSWorkspace.shared.activateFileViewerSelecting([URL(fileURLWithPath: session.folderPath)])
            } label: {
                Text(session.folderPath).font(.caption).lineLimit(1).truncationMode(.middle)
            }
            .buttonStyle(.link)
            .help("Reveal in Finder")
            Spacer()
            Button("Rename…") { actions.rename(session) }
            Button(role: .destructive) {
                actions.delete(session)
            } label: {
                Label("Delete…", systemImage: "trash")
            }
        }
        .padding(10)
    }
}

/// One session's terminal with its state around it: the error line, the
/// clipboard hint, the disconnected bar (Reconnect), the exit bar (Restart /
/// Start fresh), or `notStarted` when the center runs nothing for it.
struct TerminalSessionPane<NotStarted: View>: View {
    let session: TerminalSession?
    let error: String?
    /// Covered by an expanded ask drawer: the terminal never takes focus.
    var obscured = false
    @Environment(\.askDrawerCovers) private var drawerCovers
    @ViewBuilder let notStarted: () -> NotStarted
    @Environment(AppState.self) private var appState

    var body: some View {
        let center = appState.terminalCenter
        let state = session.flatMap { center.states[$0.id] }
        let vm = appState.workbenchesViewModel
        VStack(spacing: 0) {
            if let error {
                Text(error)
                    .font(.caption)
                    .foregroundStyle(.red)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(8)
                Divider()
            }
            switch state {
            case .running?:
                if let session { SessionLineHint(center: center, session: session, asks: vm?.asks) }
                host(center)
                if let session, let link = center.hostLinks[session.id] {
                    Divider()
                    HostDisconnectedBar(link: link) { center.reconnect(sessionID: session.id) }
                }
            case let .exited(code)?:
                host(center)
                Divider()
                HStack {
                    let recorded = session.map { !center.endedUnmarked($0.id) } ?? true
                    Text(TerminalLaunch.exitMessage(code: code, agent: session?.kind.agent, recorded: recorded))
                        .font(.caption).foregroundStyle(.secondary)
                    Spacer()
                    // A failed resume fails again on Restart: only a new id gets out.
                    if let session, vm?.resumeFailed.contains(session.id) == true {
                        Button("Start fresh") { Task { await vm?.startFresh(session, placement: .inPlace) } }
                    }
                    Button("Restart") {
                        if let session { Task { await vm?.open(session, placement: .inPlace) } }
                    }
                }
                .padding(8)
            case let .unavailable(message)?:
                Text(message).foregroundStyle(.secondary).frame(maxWidth: .infinity, maxHeight: .infinity)
            case nil:
                notStarted().frame(maxWidth: .infinity, maxHeight: .infinity)
            }
            if let session, center.extraHostRuns[session.id] != nil || center.earlierHostRows.contains(session.id) {
                Divider()
                OtherHostRunBar(earlier: center.extraHostRuns[session.id] == nil) {
                    await center.stopLiveHostRuns(of: session.id)
                }
            }
        }
    }

    @ViewBuilder
    private func host(_ center: TerminalCenter) -> some View {
        if let session, let process = center.process(for: session.id) {
            TerminalHost(session: process, focusSerial: center.keyboardFocusSerial(for: session.id),
                         focusSince: center.keyboardFocusRequest.flatMap { $0.sessionID == session.id ? $0.since : nil },
                         obscured: obscured || drawerCovers) { [id = session.id] in center.takeKeepKeyboard(id) }
        }
    }
}

/// Under a running session whose session host connection is lost (#1086):
/// the run may still be going, so there is no Restart — only Reconnect,
/// which looks the run up now. The session retries on its own until its
/// retries run out (`.lost`).
private struct HostDisconnectedBar: View {
    let link: HostedTerminalSession.HostLink
    let reconnect: () -> Void

    var body: some View {
        HStack(spacing: Spacing.regular) {
            if link == .reconnecting {
                ProgressView().controlSize(.small)
            }
            Text(text)
                .font(.caption)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
            Spacer()
            Button("Reconnect", action: reconnect)
                .buttonStyle(.kitSecondary)
                .controlSize(.small)
        }
        .padding(Spacing.regular)
    }

    private var text: String {
        switch link {
        case .connected, .reconnecting:
            "Disconnected from the session host — reconnecting…"
        case let .lost(reason) where reason.isEmpty:
            "Disconnected from the session host. The session may still be running."
        case let .lost(reason):
            "Disconnected from the session host (\(reason)). The session may still be running."
        }
    }
}

/// Under a session the session host runs another live run of (#1086: a
/// Restart before the fix could launch one beside a lost run): it shares
/// the session's transcript and folder, so the owner can stop it. Stop
/// leaves the shown run alone; a failure says why and keeps the bar.
private struct OtherHostRunBar: View {
    /// The run is in an earlier session host (#3134), not this one.
    var earlier = false
    /// Stops the other runs; the reason when it could not.
    let stop: () async -> String?
    @State private var failure: String?
    @State private var stopping = false

    var body: some View {
        HStack(spacing: Spacing.regular) {
            Text(failure.map { "Could not stop the other run: \($0)" }
                ?? (earlier ? "This session still runs in an earlier session host."
                    : "Another run of this session is still running in the session host."))
                .font(.caption)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
            Spacer()
            Button("Stop") {
                stopping = true
                Task {
                    failure = await stop()
                    stopping = false
                }
            }
            .buttonStyle(.kitSecondary)
            .controlSize(.small)
            .disabled(stopping)
        }
        .padding(Spacing.regular)
    }
}

/// The bar over a session's terminal for a line not sent yet: an ask's
/// answer (`answerHints`), else a pasted or copied line (`pasteHints`,
/// `clipboardHints`); nothing without one. Over the Watchman view
/// (`heldBy`) a line the owner must send says what to take back first.
struct SessionLineHint: View {
    let center: TerminalCenter
    let session: TerminalSession
    let asks: OwnerAsksViewModel?
    /// How Watchman has the session; nil over its terminal.
    var heldBy: WatchmanArmedState?
    /// The agent's events are lost: a line left typed says to look first.
    private var eventsLost: Bool { center.eventsLost(session.id) }
    /// So does one whose agent has a tool call open: it may wait at a prompt.
    private var toolOpen: Bool { center.toolCallOpen(session.id) }

    var body: some View {
        let shared = center.sharedPrompts.contains(session.id)
        let copied = center.clipboardHints.contains(session.id)
        let returnHeld = center.heldReturns[session.id] != nil
        if center.states[session.id] != .running {
            EmptyView()
        } else if let hint = center.answerHints[session.id] {
            AnswerReturnHint(
                hint: hint, returnHeld: returnHeld, shared: shared, eventsLost: eventsLost, toolOpen: toolOpen,
                agent: session.kind.agent, heldBy: heldBy
            ) {
                // A held answer's Dismiss cancels its typing: the brief lists it.
                if hint.isHeld, let asks {
                    asks.cancelHeldAnswers(sessionID: session.id)
                } else {
                    center.dismissClipboardHint(sessionID: session.id)
                }
            }
            Divider()
        } else if copied || center.pasteHints.contains(session.id) {
            HStack {
                Label(pasteNote(copied: copied, returnHeld: returnHeld, shared: shared),
                      systemImage: copied ? "doc.on.clipboard" : returnHeld ? "hourglass" : "checkmark")
                    .font(.caption).foregroundStyle(.secondary)
                Spacer()
                Button("Dismiss") { center.dismissClipboardHint(sessionID: session.id) }
                    .controlSize(.small)
            }
            .padding(Spacing.regular)
            Divider()
        }
    }

    private func pasteNote(copied: Bool, returnHeld: Bool, shared: Bool) -> String {
        let agent = session.kind.agent
        if !copied, returnHeld { return OwnerAsksViewModel.returnHeldNote(into: agent) }
        let note = if copied {
            OwnerAsksViewModel.copiedNote
        } else {
            OwnerAsksViewModel.pastedNote(into: agent, besideText: shared, eventsLost: eventsLost, toolOpen: toolOpen)
        }
        return heldBy.map { WatchmanArmingCopy.takeBackFirst($0, note: note) } ?? note
    }
}

/// Over a terminal holding an ask's answer not sent yet (boards #364,
/// #379): typed (press Return — a permission prompt appeared before
/// Watchtower's own Return), copied (paste, then Return), held behind a
/// permission prompt (it goes once the prompt is resolved; after a minute
/// the bar says it still waits) or queued behind another answer; Dismiss
/// cancels a held one's delivery, the brief lists the answer. Prominent on
/// purpose. Goes with the owner's next input in the session (not a held
/// one), the delivery, or Dismiss (`TerminalCenter.answerHints`). A typed
/// one says when other text not sent shares its prompt (`shared`, board #380).
private struct AnswerReturnHint: View {
    let hint: TerminalCenter.AnswerHint
    /// The session host holds the typed line's Return: nothing to press.
    let returnHeld: Bool
    let shared: Bool
    let eventsLost: Bool
    let toolOpen: Bool
    /// The session's agent, named in the held text.
    let agent: AgentKind?
    let heldBy: WatchmanArmedState?
    let dismiss: () -> Void

    var body: some View {
        HStack(spacing: 8) {
            Image(systemName: symbol)
                .font(.body.weight(.semibold))
                .foregroundStyle(Color.accentColor)
                .accessibilityHidden(true)
            Text(text)
                .font(.callout.weight(.semibold))
                .fixedSize(horizontal: false, vertical: true)
            Spacer(minLength: 8)
            Button("Dismiss", action: dismiss)
                .controlSize(.small)
                .help(hint.isHeld ? "Don't send it — the agent gets it in the session's next brief" : "")
        }
        .padding(.horizontal, 10)
        .padding(.vertical, 8)
        .background(Color.accentColor.opacity(0.15))
    }

    private var symbol: String {
        switch hint {
        case .typed: returnHeld ? "hourglass" : "return"
        case .copied: "doc.on.clipboard"
        case .held, .stillHeld, .heldEventsLost, .queued: "hourglass"
        }
    }

    private var text: String {
        switch hint {
        case .typed where returnHeld: OwnerAsksViewModel.answerReturnHeldNote
        case .typed, .copied: heldBy.map { WatchmanArmingCopy.takeBackFirst($0, note: note) } ?? note
        case .held, .stillHeld, .heldEventsLost, .queued: note
        }
    }

    private var note: String {
        switch hint {
        case .typed: OwnerAsksViewModel.answerTypedNote(besideText: shared, eventsLost: eventsLost, toolOpen: toolOpen)
        case .copied: OwnerAsksViewModel.answerCopiedNote
        case .held: OwnerAsksViewModel.answerHeldNote(for: agent)
        case .stillHeld: OwnerAsksViewModel.answerStillHeldNote
        case .heldEventsLost: OwnerAsksViewModel.answerEventsLostNote(for: agent)
        case .queued: OwnerAsksViewModel.answerQueuedNote
        }
    }
}

/// Hosts a session's NSView. Dismantling the host only removes the view from
/// the hierarchy — the center keeps it (and the process) alive.
private struct TerminalHost: NSViewRepresentable {
    let session: any TerminalSessionProcess
    /// `TerminalCenter.keyboardFocusSerial(for:)` of this session.
    let focusSerial: Int?
    /// That request's `since` (its gesture's keyboard event number).
    let focusSince: Int?
    /// Under an expanded ask drawer: no attach or request moves focus here.
    let obscured: Bool
    /// Asked on an attach: true leaves the keyboard where it is
    /// (`TerminalCenter.takeKeepKeyboard`, board #412).
    let keepsKeyboard: () -> Bool

    func makeNSView(context: Context) -> TerminalContainerView {
        let container = TerminalContainerView()
        attach(to: container)
        return container
    }

    func updateNSView(_ container: TerminalContainerView, context: Context) {
        attach(to: container)
    }

    static func dismantleNSView(_ container: TerminalContainerView, coordinator: ()) {
        container.subviews.forEach { $0.removeFromSuperview() }
    }

    private func attach(to container: TerminalContainerView) {
        TerminalHostAttachment.show(
            session.view, in: container, focusSerial: focusSerial, focusSince: focusSince, obscured: obscured,
            keepsKeyboard: keepsKeyboard
        )
    }
}

/// The keyboard request serial a host of a terminal honoured last, kept on
/// the terminal view (which outlives its hosts), for `TerminalHostAttachment.show`.
/// A session's later view (a relaunch, an adopted process) gets no request
/// of the earlier one: `TerminalCenter` drops it when it replaces the view.
@MainActor
enum HonouredFocus {
    private final class Box {
        let serial: Int
        init(_ serial: Int) { self.serial = serial }
    }

    nonisolated(unsafe) private static var key: UInt8 = 0

    static func serial(of terminal: NSView) -> Int? {
        (objc_getAssociatedObject(terminal, &key) as? Box)?.serial
    }

    static func set(_ serial: Int, of terminal: NSView) {
        objc_setAssociatedObject(terminal, &key, Box(serial), .OBJC_ASSOCIATION_RETAIN_NONATOMIC)
    }
}

/// How a host shows one session's view. SwiftUI reuses the same host when the
/// page switches to another project, so the container can still hold the
/// previous project's terminal: it must be the only subview afterwards, or
/// switching back leaves the other project's terminal on top — on screen and
/// taking the keystrokes.
enum TerminalHostAttachment {
    /// Terminal.app-like inner margin on every side. The terminal's own frame
    /// is inset (not padded inside it), so SwiftTerm computes cols/rows from
    /// the space it really has and the last column is never clipped. What is
    /// left over past the last whole cell (right, bottom) SwiftTerm paints in
    /// the same background, so those edges read up to one cell wider.
    static let margin: CGFloat = 10

    /// `insetBy` would turn a container smaller than two margins into a null
    /// rect; this clamps to an empty frame instead.
    static func contentFrame(in bounds: NSRect) -> NSRect {
        NSRect(x: bounds.minX + margin, y: bounds.minY + margin,
               width: max(0, bounds.width - 2 * margin), height: max(0, bounds.height - 2 * margin))
    }

    /// Makes `terminal` the container's only subview. Returns whether
    /// anything changed (the caller then moves keyboard focus to it).
    @MainActor
    @discardableResult
    static func attach(_ terminal: NSView, to container: NSView) -> Bool {
        let others = container.subviews.filter { $0 !== terminal }
        if terminal.superview === container, others.isEmpty { return false }
        others.forEach { $0.removeFromSuperview() }
        if terminal.superview !== container {
            terminal.removeFromSuperview()
            // A new host's container is still 0×0 here: an empty frame would
            // hide every Metal redraw until the next resize (#2554).
            // `TerminalContainerView.resizeSubviews` sizes it once laid out.
            let frame = contentFrame(in: container.bounds)
            if !frame.isEmpty { terminal.frame = frame }
            container.addSubview(terminal)
        }
        return true
    }

    /// Whether the host moves the keyboard into its terminal: after an
    /// attach that changed something, or for a focus request
    /// (`TerminalCenter.requestKeyboardFocus`) it has not honoured yet —
    /// never while an expanded ask drawer covers it (`obscured`; such a
    /// request is dropped, not kept for later).
    /// An attach covered by `keepsKeyboard` (an ask switched from the
    /// keyboard) moves nothing either; a request still does.
    static func needsFocus(attached: Bool, requested: Int?, honoured: Int?, obscured: Bool = false, keepsKeyboard: Bool = false) -> Bool {
        !obscured && ((attached && !keepsKeyboard) || (requested != nil && requested != honoured))
    }

    /// What a host does on each update: shows `terminal` and settles its
    /// focus. The request serial honoured is kept on the terminal itself,
    /// not the host: a host rebuilt later (Workchat → Terminal) reads the
    /// center's last request again, and one a host of this terminal
    /// honoured already is no new row click — the fresh attach then
    /// focuses like any attach (#1150).
    @MainActor
    static func show(
        _ terminal: NSView,
        in container: TerminalContainerView,
        focusSerial: Int?,
        focusSince: Int?,
        obscured: Bool,
        keepsKeyboard: () -> Bool
    ) {
        let honoured = HonouredFocus.serial(of: terminal)
        let attached = attach(terminal, to: container)
        let keeps = attached && keepsKeyboard()
        let focus = needsFocus(
            attached: attached, requested: focusSerial, honoured: honoured, obscured: obscured, keepsKeyboard: keeps
        )
        let explicit = focusSerial != nil && focusSerial != honoured
        if let focusSerial { HonouredFocus.set(focusSerial, of: terminal) }
        settleFocus(
            terminal, in: container, focus: focus, explicit: explicit, since: explicit ? focusSince : nil,
            keptOff: keptOff(obscured: obscured, attached: attached, keepsKeyboard: keeps)
        )
    }

    /// The terminal may not take the keyboard now: covered (an ask drawer,
    /// a page screen), or attached by an ask switched from the keyboard
    /// (`keepsKeyboard`, board #412). A focus still pending is dropped.
    static func keptOff(obscured: Bool, attached: Bool, keepsKeyboard: Bool) -> Bool {
        obscured || (attached && keepsKeyboard)
    }

    /// After an attach: the focus `needsFocus` decided goes to the
    /// container (`focusTerminal`; `explicit` for a keyboard request not
    /// honoured yet). A terminal covered or kept from the keyboard
    /// (`keptOff`) also drops a focus still pending from an earlier
    /// update — waiting for the window, or for its turn.
    @MainActor
    static func settleFocus(
        _ terminal: NSView,
        in container: TerminalContainerView,
        focus: Bool,
        explicit: Bool = false,
        since: Int? = nil,
        keptOff: Bool
    ) {
        if focus {
            container.focusTerminal(terminal, explicit: explicit, since: since)
        } else if keptOff {
            container.cancelFocus()
        }
    }

    /// The terminal of `window` gives up the keyboard when it has it; a field keeps its caret.
    @MainActor
    static func releaseKeyboard(in window: NSWindow?) {
        if terminalHasFocus(in: window) { window?.makeFirstResponder(nil) }
    }

    /// Whether the keyboard is in a session's terminal (a view inside a
    /// `TerminalContainerView`) of `window`.
    @MainActor
    static func terminalHasFocus(in window: NSWindow?) -> Bool {
        var view = window?.firstResponder as? NSView
        while let current = view {
            if current is TerminalContainerView { return true }
            view = current.superview
        }
        return false
    }
}

/// The host's container: keeps its terminal inset by `TerminalHostAttachment.margin`
/// on every resize, and fills the margin with the terminal layer's own
/// background — observed, so an OSC 11 colour change or reverse video
/// (both repaint SwiftTerm's layer) recolours the margin with it, and the
/// padding never reads as a differently coloured frame. SwiftTerm's Metal
/// renderer, on while the terminal is in a window, clears that layer: the
/// margin then takes the terminal's own background
/// (`PalettedTerminalView.marginColor`).
final class TerminalContainerView: NSView {
    private weak var observedTerminal: NSView?
    private var backgroundObservation: NSKeyValueObservation?
    /// A focus asked of this container.
    private struct PendingFocus {
        weak var terminal: NSView?
        /// `keyboardEvents` when it was asked.
        let asked: Int
        /// From a keyboard request (a row click), not an attach alone.
        let explicit: Bool
    }

    /// The focus whose turn found no window: it is given when the
    /// container enters one; dropped when its terminal leaves the container.
    private var waitingForWindow: PendingFocus?
    /// Counts `focusTerminal` and `cancelFocus` calls: a queued focus runs
    /// only while it is still the latest.
    private var focusRequests = 0
    /// Numbers the keyboard events a pending focus is weighed against, each
    /// kept as its window's latest (`WindowKeyboardState`):
    /// - a sessions panel taking the keyboard on the owner's request
    ///   (`SessionsPanelKeyView.KeyView.takePanelKeyboard`): a focus asked
    ///   before its window's latest claim gives way — the owner's later
    ///   choice; a claim in another window leaves it alone, and a panel or
    ///   list that only holds the keyboard from before is still overridden;
    /// - any other move of the window's first responder the panel sees
    ///   (not the list's own give-back): a focus from a keyboard request
    ///   yields to typed input only when the keyboard moved there after it
    ///   was asked.
    private static var keyboardEvents = 0

    static func panelClaimedKeyboard(in window: NSWindow) {
        keyboardEvents += 1
        WindowKeyboardState.of(window).latestClaim = keyboardEvents
    }

    /// The keyboard event number now: a gesture takes it, and a focus it
    /// asks for is weighed from there (`since`).
    static var keyboardEventCount: Int { keyboardEvents }

    static func keyboardMoved(in window: NSWindow) {
        keyboardEvents += 1
        WindowKeyboardState.of(window).latestMove = keyboardEvents
    }

    override init(frame frameRect: NSRect) {
        super.init(frame: frameRect)
        setUpLayer()
    }

    required init?(coder: NSCoder) {
        super.init(coder: coder)
        setUpLayer()
    }

    /// Clips: a container collapsed below its margins keeps the terminal's
    /// earlier, larger frame (`resizeSubviews`), which must not paint over
    /// the workbench around it (`clipsToBounds` is off by default since
    /// macOS 14).
    private func setUpLayer() {
        wantsLayer = true
        clipsToBounds = true
    }

    /// A container with no room inside its margins (emptied by SwiftUI for
    /// a moment on a quick switch) leaves the terminal's frame as it was
    /// (#2554). Once it has room again, the terminal is asked for a frame
    /// even at an unchanged size: one that already had the size its host
    /// now gives it drew its last frame while the host was still 0×0, and a
    /// stopped session sends no output to draw another.
    override func resizeSubviews(withOldSize oldSize: NSSize) {
        let frame = TerminalHostAttachment.contentFrame(in: bounds)
        guard !frame.isEmpty else { return }
        let hadRoom = !TerminalHostAttachment.contentFrame(in: NSRect(origin: .zero, size: oldSize)).isEmpty
        for subview in subviews {
            let sizeBefore = subview.frame.size
            subview.frame = frame
            // A size change asks for its own frame (`setFrameSize`).
            if !hadRoom, sizeBefore == frame.size, let terminal = subview as? PalettedTerminalView {
                terminal.requestMetalFrame()
            }
        }
    }

    /// Moves the keyboard into `terminal` on the next main-queue turn
    /// (after the update that asked). A new host SwiftUI has not put in
    /// the window by then (#1150) gives it once it is in one — unless the
    /// owner is typing elsewhere (`yields`). Only while `terminal` is still
    /// the one shown: a reused host may have swapped in a terminal that
    /// asked for nothing. `explicit`: from a keyboard request (a row click);
    /// `since`: the keyboard event number of its gesture — a panel claim or
    /// typing after the click wins, also here in the window already.
    func focusTerminal(_ terminal: NSView, explicit: Bool = false, since: Int? = nil) {
        focusRequests += 1
        let request = focusRequests
        let focus = PendingFocus(terminal: terminal, asked: since ?? Self.keyboardEvents, explicit: explicit)
        DispatchQueue.main.async { [weak self] in
            guard let self, request == focusRequests, let terminal = focus.terminal,
                  subviews.first === terminal else { return }
            guard let window else {
                waitingForWindow = focus
                return
            }
            // A keyboard request is weighed from its gesture here too.
            guard focus.explicit ? !Self.yields(focus, in: window)
                : WindowKeyboardState.of(window).latestClaim <= focus.asked else { return }
            window.makeFirstResponder(terminal)
        }
    }

    override func viewDidMoveToWindow() {
        super.viewDidMoveToWindow()
        guard let focus = waitingForWindow, window != nil else { return }
        waitingForWindow = nil
        let request = focusRequests
        DispatchQueue.main.async { [weak self] in
            guard let self, request == focusRequests, let terminal = focus.terminal,
                  subviews.first === terminal else { return }
            // Out of the window again before this turn: it waits on.
            guard let window else {
                waitingForWindow = focus
                return
            }
            guard !Self.yields(focus, in: window) else { return }
            window.makeFirstResponder(terminal)
        }
    }

    /// A focus given once its container is in the window gives way to the
    /// panel's later claim, and to typed input (`holdsTypedInput`) — for a
    /// keyboard request only when the keyboard moved there after it was
    /// asked: the terminal the owner left by a row click is no reason to
    /// stay.
    private static func yields(_ focus: PendingFocus, in window: NSWindow) -> Bool {
        let state = WindowKeyboardState.of(window)
        if state.latestClaim > focus.asked { return true }
        guard holdsTypedInput(window.firstResponder) else { return false }
        return !focus.explicit || state.latestMove > focus.asked
    }

    /// Drops a focus still pending — queued for its turn or waiting for
    /// the window: the terminal is covered or kept from the keyboard now
    /// (dropped, not kept).
    func cancelFocus() {
        focusRequests += 1
        waitingForWindow = nil
    }

    /// The deferred focus yields only to typed input: a text view or field
    /// editor, a web editor (Monaco) or a terminal. Anything else — the
    /// window itself, the sessions list a row click left it in, the
    /// panel's key view — gives way to the terminal.
    static func holdsTypedInput(_ responder: NSResponder?) -> Bool {
        var view = responder as? NSView
        if view is NSText { return true }
        while let current = view {
            if current is WKWebView || current is TerminalContainerView { return true }
            view = current.superview
        }
        return false
    }

    override func didAddSubview(_ subview: NSView) {
        super.didAddSubview(subview)
        observedTerminal = subview
        backgroundObservation = subview.layer?.observe(\.backgroundColor, options: [.initial, .new]) { [weak self, weak subview] terminalLayer, _ in
            let color = terminalLayer.backgroundColor
            MainActor.assumeIsolated {
                guard let subview else { return }
                self?.layer?.backgroundColor = PalettedTerminalView.marginColor(layerColor: color, of: subview)
            }
        }
    }

    override func willRemoveSubview(_ subview: NSView) {
        super.willRemoveSubview(subview)
        // A swap (or the host's dismantle) drops a wait for the window.
        if subview === waitingForWindow?.terminal { waitingForWindow = nil }
        guard subview === observedTerminal else { return }
        backgroundObservation = nil
        observedTerminal = nil
        layer?.backgroundColor = nil
    }
}

/// Keyboard facts of one window the terminal focus reads (#1150), kept on
/// the window itself so they go with it.
@MainActor
final class WindowKeyboardState {
    /// `TerminalContainerView`'s number of the panel's latest claim here.
    var latestClaim = 0
    /// Its number of the latest move of the first responder here.
    var latestMove = 0

    nonisolated(unsafe) private static var key: UInt8 = 0

    static func of(_ window: NSWindow) -> WindowKeyboardState {
        if let state = objc_getAssociatedObject(window, &key) as? WindowKeyboardState { return state }
        let state = WindowKeyboardState()
        objc_setAssociatedObject(window, &key, state, .OBJC_ASSOCIATION_RETAIN_NONATOMIC)
        return state
    }
}
