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

/// Close Session… on a session's own screen (the workchat, the Watchman chat): the confirmation the menu opens by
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

    private func close() {
        Task {
            do {
                try await env.sessionStarts.close(sessionID: sessionID)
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
    /// the live confirmation is asked instead and nothing is sent.
    func closeConfirmation(
        _ shown: Binding<SessionActionsModel.CloseConfirmation?>,
        current: @escaping () -> SessionActionsModel.CloseConfirmation?,
        onConfirm: @escaping () -> Void
    ) -> some View {
        confirmationDialog(
            shown.wrappedValue?.title ?? "",
            isPresented: Binding(get: { shown.wrappedValue != nil }, set: { if !$0 { shown.wrappedValue = nil } }),
            titleVisibility: .visible,
            presenting: shown.wrappedValue
        ) { item in
            Button(item.button, role: .destructive) {
                if let live = item.confirm(against: current()) {
                    // After this dialog has gone, or its dismissal clears the new one.
                    Task { @MainActor in shown.wrappedValue = live }
                } else {
                    onConfirm()
                }
            }
            Button("Cancel", role: .cancel) {}
        } message: { item in
            Text(item.detail)
        }
    }
}

/// The close's feed rows and kept card where the screen has no feed of its own to put them in (the Watchman chat).
struct SessionCloseStatusView: View {
    @Environment(AppEnvironment.self) private var env
    let actions: SessionActionsModel
    let sessionID: Int64
    @State private var dismissError: String?

    var body: some View {
        if !actions.closeRows.isEmpty || actions.keptNotice != nil {
            VStack(alignment: .leading, spacing: Spacing.regular) {
                ForEach(actions.closeRows) { row in
                    StopRowView(row: row) { pending in
                        do {
                            try env.sessionStarts.dismiss(pending)
                        } catch {
                            dismissError = BoardWriteText.sendError(error)
                        }
                    }
                }
                if let kept = actions.keptNotice {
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
