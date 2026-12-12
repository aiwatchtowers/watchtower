import SwiftUI
import WatchtowerCore

/// "Session deleted" / "N sessions deleted" with Undo while the Undo
/// window of a delete batch runs (board #480, PROJ-17, spec
/// 2026-10-12-sessions-panel-design §4.5): in its own bar under the
/// panel's list (above FILES), or over the page while the panel is hidden.
/// Undo restores the whole batch and hands the keyboard to the panel,
/// where ⌘Z does the same. Gone on Undo or once the batch is committed.
/// In its place, when no Undo window runs, the quiet notice of the
/// background cleanups that ended clean (board #1716), for 6 s.
struct SessionDeleteToast: View {
    @Bindable var vm: WorkbenchesViewModel

    var body: some View {
        if vm.pendingDeleteToast == nil, let notice = vm.cleanupNotice {
            SessionCleanupNoticeBar(notice: notice)
        } else if let text = vm.pendingDeleteToast {
            HStack(spacing: 8) {
                Text(text)
                    .font(.callout)
                    .lineLimit(1)
                Spacer(minLength: 4)
                Button("Undo") {
                    vm.requestPanelKeyboard()
                    Task { await vm.undoPendingDeletes() }
                }
                .buttonStyle(.borderless)
                .accessibilityLabel("Undo delete")
                .help("Restore what was deleted (⌘Z in the sessions panel)")
            }
            .deleteBarChrome()
            .accessibilityElement(children: .contain)
            .onChange(of: text, initial: true) { _, text in
                AccessibilityNotification.Announcement("\(text). Undo is available.").post()
            }
        }
    }
}

/// "Session is yours · Undo" for 8 s after a Take back, then, when Undo did
/// not run, why (spec 2026-12-09-watchman-mode §4). On the delete bar's
/// places, above it.
struct WatchmanTakeBackBar: View {
    let center: WatchmanCenter

    private typealias Copy = WatchmanArmingCopy

    var body: some View {
        if let toast = center.takeBackToast {
            HStack(spacing: Spacing.small) {
                switch toast.phase {
                case .offered, .undoing:
                    Text(Copy.sessionIsYours)
                    if toast.takenAt != nil {
                        Text("·").foregroundStyle(.secondary)
                        Button(Copy.undo) {
                            // A refusal shows in this bar.
                            Task { try? await center.undoTakeBack(sessionID: toast.sessionID) }
                        }
                        .buttonStyle(.kitQuiet)
                        .disabled(toast.phase == .undoing)
                        .accessibilityLabel("Undo Take back")
                    }
                    if toast.phase == .undoing { ProgressView().controlSize(.mini) }
                case let .refused(line):
                    Text(line).lineLimit(2).help(line)
                }
                Spacer(minLength: 0)
            }
            .font(.callout)
            .deleteBarChrome()
            .accessibilityElement(children: .contain)
            .onChange(of: toast, initial: true) { _, toast in announce(toast) }
        }
    }

    private func announce(_ toast: WatchmanTakeBackToast) {
        switch toast.phase {
        case .offered:
            let undo = toast.takenAt == nil ? "" : " Undo is available."
            AccessibilityNotification.Announcement("\(Copy.sessionIsYours).\(undo)").post()
        case .undoing: break
        case let .refused(line): AccessibilityNotification.Announcement(line).post()
        }
    }
}

/// "Cleaned up “T”: removed 3 worktrees and 12 branches (~2.1 GB)." on the
/// Undo bar's place (spec 2026-11-10-auto-cleanup-on-session-delete §3):
/// the lead in the success tone, the rest plain; several deletes in a row
/// read as one joined notice. The subagent records note, when there is one,
/// is a second plain line (spec §2a, mockup state 6b). The view model hides
/// it after `cleanupNoticeDuration`.
struct SessionCleanupNoticeBar: View {
    let notice: SessionCleanupNotice

    var body: some View {
        // Each part wraps in a narrow panel: the sentence (a joined notice
        // with kept items is the longest) takes up to three lines, the note
        // up to two, five in all.
        VStack(alignment: .leading, spacing: Spacing.tight) {
            Text(sentence)
                .lineLimit(3)
            if let note = notice.note {
                Text(note)
                    .lineLimit(2)
            }
        }
        .font(.callout)
        .fixedSize(horizontal: false, vertical: true)
        .frame(maxWidth: .infinity, alignment: .leading)
        .deleteBarChrome()
        .accessibilityElement(children: .combine)
        .onChange(of: notice.text, initial: true) { _, text in
            AccessibilityNotification.Announcement(text).post()
        }
    }

    private var sentence: AttributedString {
        var lead = AttributedString(notice.lead)
        lead.font = .callout.weight(.semibold)
        lead.foregroundColor = Tone.success
        return lead + AttributedString(notice.rest)
    }
}

private extension View {
    /// The bar under the sessions list that the Undo bar and the cleanup
    /// notice share: a material plate with a hairline, sliding in from the
    /// bottom.
    func deleteBarChrome() -> some View {
        padding(.horizontal, Spacing.cozy)
            .padding(.vertical, Spacing.compact)
            .background(.regularMaterial, in: RoundedRectangle(cornerRadius: Radius.row))
            .overlay(RoundedRectangle(cornerRadius: Radius.row).strokeBorder(.separator))
            .padding(Spacing.regular)
            .transition(.move(edge: .bottom).combined(with: .opacity))
    }
}

/// The ✕ of a session row whose agent is not working
/// (`SessionDeletePolicy.isQuick`): deletes it at once, with Undo. Shown
/// while the row is hovered or under the panel cursor; it sits outside the
/// row's open click, which would start the session.
struct SessionRowDeleteButton: View {
    let onDelete: () -> Void

    var body: some View {
        Button(action: onDelete) {
            Image(systemName: "xmark.circle.fill")
                .foregroundStyle(.secondary)
        }
        .buttonStyle(.borderless)
        .help("Delete session")
        .accessibilityLabel("Delete session")
    }
}
