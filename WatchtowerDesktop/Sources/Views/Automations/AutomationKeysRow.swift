import AppKit
import SwiftUI
import WatchtowerCore

/// The automation card's Keys row (spec §3.2, D14): **Record** captures up
/// to three letter or digit keys by key code through a local key monitor
/// (no Accessibility permission) — ↩ or a 1.5 s pause ends it, Esc cancels;
/// **Clear** removes them. Shown only when the app registers hotkeys
/// (`AppState.automationKeys`).
struct AutomationKeysRow: View {
    @Environment(AppState.self) private var appState: AppState?
    let automationID: Int64
    /// Automation names by id, for "Already starts <name>".
    let names: () -> [Int64: String]

    var body: some View {
        if let keys = appState?.automationKeys {
            AutomationKeysRecorderRow(keys: keys, automationID: automationID, names: names)
                .id(automationID)
        }
    }
}

/// The live row: the stored sequence, the recorder and the leader's state.
private struct AutomationKeysRecorderRow: View {
    let keys: LeaderHotKeyController
    let automationID: Int64
    let names: () -> [Int64: String]

    @State private var recorder: KeySequenceRecorder?
    @State private var monitor: Any?

    var body: some View {
        let state = rowState
        AutomationKeysRowContent(state: state, onRecord: record, onClear: clear)
        .onAppear {
            if recorder == nil {
                recorder = KeySequenceRecorder(automationID: automationID, sequences: keys.sequences, names: names)
            }
        }
        .onChange(of: recorder?.isRecording ?? false) { _, recording in
            if !recording { stopMonitor() }
        }
        .onDisappear {
            recorder?.cancel()
            stopMonitor()
        }
    }

    private var rowState: AutomationKeysRowState {
        _ = keys.revision // re-read when the defaults change
        let stored = keys.sequences.sequence(for: automationID)
        let conflict = stored == nil ? nil : keys.sequences.conflict(for: automationID, names: names())
        return .make(sequence: stored, conflict: conflict, recording: recorder?.isRecording ?? false,
                     recorded: recorder?.keys ?? "", error: recorder?.error, leader: keys.leaderStatus)
    }

    private func record() {
        guard let recorder else { return }
        recorder.start()
        stopMonitor()
        monitor = NSEvent.addLocalMonitorForEvents(matching: .keyDown) { event in
            switch event.keyCode {
            case 53: recorder.cancel() // Esc
            case 36, 76: recorder.finish() // Return, Enter
            default: recorder.press(keyCode: event.keyCode)
            }
            return nil
        }
    }

    private func clear() {
        recorder?.clear()
    }

    private func stopMonitor() {
        if let monitor { NSEvent.removeMonitor(monitor) }
        monitor = nil
    }
}

/// The Keys row as drawn: "Keys", then the leader and the keycaps (or the
/// keys recorded so far), the line under them, and **Record** / **Clear**.
struct AutomationKeysRowContent: View {
    let state: AutomationKeysRowState
    let onRecord: () -> Void
    let onClear: () -> Void

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.medium) {
            Text("Keys")
                .font(.caption.weight(.semibold))
                .foregroundStyle(.secondary)
                .textCase(.uppercase)
            VStack(alignment: .leading, spacing: Spacing.small) {
                HStack(spacing: Spacing.compact) {
                    if let leader = state.leader {
                        KeyCap(text: leader)
                        Text("then").font(.callout).foregroundStyle(.secondary)
                    }
                    if let chips = state.chips {
                        KeyCap(text: chips)
                    } else if !state.isRecording {
                        Text("None").font(.callout).foregroundStyle(.secondary)
                    }
                }
                if let notice = state.notice {
                    noticeText(notice)
                }
            }
            Spacer(minLength: Spacing.regular)
            if !state.isRecording {
                HStack(spacing: Spacing.small) {
                    Button("Record", action: onRecord)
                    if state.canClear {
                        Button("Clear", action: onClear)
                    }
                }
                .buttonStyle(.kitQuiet)
                .controlSize(.small)
            }
        }
        .padding(Spacing.medium)
        .card()
        .accessibilityElement(children: .contain)
        .accessibilityLabel("Keys")
    }

    @ViewBuilder
    private func noticeText(_ notice: AutomationKeysRowState.Notice) -> some View {
        switch notice {
        case let .hint(text):
            Text(text).font(.caption).foregroundStyle(.secondary)
        case let .warning(text):
            Text(text).font(.caption).foregroundStyle(Tone.warning)
        }
    }
}
