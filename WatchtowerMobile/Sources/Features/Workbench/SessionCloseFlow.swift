import SwiftUI
import WatchtowerKit
import WatchtowerSync

extension SessionActionsModel {
    /// A session's actions as the workbench list and the Watchman screen read them (no Finish: neither offers it),
    /// under the same typing terms and in-flight sends as the workchat; nil once the session is gone.
    @MainActor
    static func current(_ sessionID: Int64, snapshot: WorkbenchReplicaSnapshot, env: AppEnvironment, now: Date) -> Self? {
        snapshot.session(sessionID).map { session in
            SessionActionsModel(
                session: session, snapshot: snapshot, inFlight: env.sessionStarts.inFlight.union(env.sessionInputs.inFlight),
                now: now, grant: snapshot.grant(for: env.linkedDevice?.deviceID),
                typingRequested: env.deviceSettings.typingRequested, closeResult: env.sessionStarts.closeResults[sessionID]
            )
        }
    }
}

/// Close Session… on a session's own screen (the workchat, Watchman's and its chat): the confirmation the menu opens by
/// setting `shown`, the send, and the way back once the tower closed the session (the app's toast says so).
private struct SessionCloseFlow: ViewModifier {
    @Environment(AppEnvironment.self) private var env
    @Environment(\.dismiss) private var dismiss
    let replica: WorkbenchReplicaModel
    let sessionID: Int64
    @Binding var shown: SessionActionsModel.CloseConfirmation?
    @State private var sendError: String?

    func body(content: Content) -> some View {
        content
            .closeConfirmation($shown, current: { current }, onConfirm: close)
            .onChange(of: env.sessionStarts.closeResults[sessionID]?.outcome == .closed, initial: true) { _, closed in
                // The tower closed it and deletes its record: back to where the session was opened from.
                if closed { dismiss() }
            }
            .alert("Couldn't send", isPresented: Binding(get: { sendError != nil }, set: { if !$0 { sendError = nil } })) {
                Button("OK", role: .cancel) {}
            } message: {
                Text(sendError ?? "")
            }
    }

    private var current: SessionActionsModel.CloseConfirmation? {
        SessionActionsModel.current(sessionID, snapshot: replica.snapshot, env: env, now: .now)?.closeConfirmation
    }

    private func close(_ item: SessionActionsModel.CloseConfirmation) {
        Task {
            do {
                try await env.sessionStarts.close(sessionID: sessionID, stop: item.stopsAgent)
            } catch {
                sendError = BoardWriteText.sendError(error)
            }
        }
    }
}

extension View {
    /// Close Session… on the session's own screen: see `SessionCloseFlow`.
    func sessionCloseFlow(
        replica: WorkbenchReplicaModel,
        sessionID: Int64,
        shown: Binding<SessionActionsModel.CloseConfirmation?>
    ) -> some View {
        modifier(SessionCloseFlow(replica: replica, sessionID: sessionID, shown: shown))
    }

    /// The close confirmation (mockup screen 2): the title names a working agent, the button stops it first.
    /// The button reads the session again (`current`): if its agent started working while the dialog was open,
    /// the live confirmation is asked instead and nothing is sent (`CloseConfirmationDialog`). `onConfirm` gets the
    /// confirmation tapped: its `stopsAgent` is the close's `stop` (the tower stops only an agent the owner was told
    /// it would stop).
    func closeConfirmation(
        _ shown: Binding<SessionActionsModel.CloseConfirmation?>,
        current: @escaping () -> SessionActionsModel.CloseConfirmation?,
        onConfirm: @escaping (SessionActionsModel.CloseConfirmation) -> Void
    ) -> some View {
        modifier(CloseConfirmationDialog(shown: shown, current: current, onConfirm: onConfirm))
    }
}

/// The close dialog's state across a tap: which confirmation is on screen (`shown`) and the live one waiting for
/// the old dialog to go (`reask`). SwiftUI runs a dialog button's action and the dismissal that clears `shown` in
/// either order; both end with the live confirmation on screen and nothing sent.
struct CloseAsk: Equatable {
    var shown: SessionActionsModel.CloseConfirmation?
    var reask: SessionActionsModel.CloseConfirmation?

    /// A tap on `item`'s button with the session as it reads now: true sends the close.
    mutating func tapped(_ item: SessionActionsModel.CloseConfirmation, current: SessionActionsModel.CloseConfirmation?) -> Bool {
        guard let live = item.confirm(against: current) else { return true }
        // The dismissal already ran (ask now) or is still to come (ask after it).
        if shown == nil { shown = live } else { reask = live }
        return false
    }

    /// The old dialog's dismissal cleared `shown`: the waiting live confirmation goes on screen.
    mutating func dismissed() {
        guard shown == nil, let next = reask else { return }
        reask = nil
        shown = next
    }
}

/// The close confirmation and its re-ask. A tap that finds the agent working now keeps the live confirmation in
/// `reask` and presents it only once the old dialog's dismissal has cleared `shown`: written earlier, the dismissal
/// would clear it and nothing would be sent or asked.
private struct CloseConfirmationDialog: ViewModifier {
    @Binding var shown: SessionActionsModel.CloseConfirmation?
    let current: () -> SessionActionsModel.CloseConfirmation?
    let onConfirm: (SessionActionsModel.CloseConfirmation) -> Void
    @State private var reask: SessionActionsModel.CloseConfirmation?

    func body(content: Content) -> some View {
        content
            .confirmationDialog(
                shown?.title ?? "",
                isPresented: Binding(get: { shown != nil }, set: { if !$0 { shown = nil } }),
                titleVisibility: .visible,
                presenting: shown
            ) { item in
                Button(item.button, role: .destructive) {
                    var ask = CloseAsk(shown: shown, reask: reask)
                    let sends = ask.tapped(item, current: current())
                    (shown, reask) = (ask.shown, ask.reask)
                    if sends { onConfirm(item) }
                }
                Button("Cancel", role: .cancel) {}
            } message: { item in
                Text(item.detail)
            }
            .onChange(of: shown == nil) { _, gone in
                guard gone else { return }
                var ask = CloseAsk(shown: shown, reask: reask)
                ask.dismissed()
                (shown, reask) = (ask.shown, ask.reask)
            }
    }
}

/// The close's feed rows and kept card where the screen has no feed of its own to put them in (the screen of a
/// session Watchman has).
/// The rows are read without the session too: after `outcome_unknown` its record is gone and the refusal stays.
struct SessionCloseStatusView: View {
    @Environment(AppEnvironment.self) private var env
    let rows: [SessionActionsModel.StopRow]
    let kept: SessionActionsModel.KeptNotice?
    let sessionID: Int64
    @State private var dismissError: String?

    /// The close's status on a screen: the actions' rows and card, else (the session gone) its overlay rows alone.
    init(actions: SessionActionsModel?, sessionID: Int64, snapshot: WorkbenchReplicaSnapshot, now: Date) {
        rows = actions?.closeRows ?? SessionActionsModel.closeRows(sessionID: sessionID, snapshot: snapshot, now: now)
        kept = actions?.keptNotice
        self.sessionID = sessionID
    }

    var body: some View {
        if !rows.isEmpty || kept != nil {
            VStack(alignment: .leading, spacing: Spacing.regular) {
                ForEach(rows) { row in
                    StopRowView(row: row) { pending in
                        do {
                            try env.sessionStarts.dismiss(pending)
                        } catch {
                            dismissError = BoardWriteText.sendError(error)
                        }
                    }
                }
                if let kept {
                    KeptNoticeView(notice: kept) { env.sessionStarts.dismissKept(sessionID: sessionID) }
                }
                if let dismissError {
                    Text(dismissError).font(TypeScale.meta).foregroundStyle(.secondary)
                }
            }
            .padding(.horizontal, Spacing.large)
            .padding(.vertical, Spacing.regular)
            .background(Color(.systemBackground))
        }
    }
}

/// "Session closed" with the cleanup's summary over every tab (mockup screen 4), wherever the owner lands after a
/// close: the workbench, Now, a board target, another session.
struct CloseToastOverlay: View {
    @Environment(AppEnvironment.self) private var env

    var body: some View {
        if let toast = env.sessionStarts.closedToast {
            // The timeline only draws it again when the toast ends (no timer); an explicit schedule hands its
            // content the entry's date, not the clock, so the clock is read here.
            TimelineView(.explicit([toast.until])) { _ in
                if toast.isShown(at: Date()) { CloseToastView(toast: toast) }
            }
        }
    }
}

/// "Session closed" and the cleanup's summary (mockup screen 4).
struct CloseToastView: View {
    let toast: CloseToast

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            Text(toast.title).font(.subheadline.weight(.semibold))
            if !toast.summary.isEmpty {
                Text(toast.summary).font(TypeScale.meta).foregroundStyle(.secondary)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(.vertical, Spacing.medium)
        .padding(.horizontal, Spacing.large)
        .background(.regularMaterial, in: Capsule())
        .padding(.horizontal, Spacing.large)
        .padding(.bottom, Spacing.wide * 3)
        .accessibilityElement(children: .combine)
    }
}
