import AppKit
import SwiftUI
import WatchtowerCore

/// The automation card's Keys row (spec §3.2, D14): **Record** captures up
/// to three letter or digit keys by key code through a local key monitor
/// on the card's window (no Accessibility permission) — ↩ or a 1.5 s pause
/// ends it; Esc, a key in another window or the window losing key cancels;
/// **Clear** removes them. Shown only when the app registers hotkeys
/// (`AppState.automationKeys`), on recipe and runnable built-in cards alike.
struct AutomationKeysRow: View {
    @Environment(AppState.self) private var appState: AppState?
    let automationID: Int64

    var body: some View {
        if let appState, let keys = appState.automationKeys {
            AutomationKeysRecorderRow(keys: keys, automationID: automationID) {
                // Automation names by id, for "Already starts <name>".
                let items = appState.automationsViewModel?.items ?? []
                return Dictionary(items.map { ($0.id, $0.automation.name) }) { first, _ in first }
            }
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
    @State private var monitor = LocalKeyRecorderMonitor()

    var body: some View {
        let state = rowState
        AutomationKeysRowContent(state: state, onRecord: record, onClear: clear)
        .onAppear {
            if recorder == nil {
                recorder = KeySequenceRecorder(automationID: automationID, sequences: keys.sequences, names: names)
            }
        }
        .onChange(of: recorder?.isRecording ?? false) { _, recording in
            if !recording { monitor.stop() }
        }
        .onDisappear {
            recorder?.cancel()
            monitor.stop()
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
        monitor.onKey = { event in
            switch event.keyCode {
            case 53: recorder.cancel() // Esc
            case 36, 76: recorder.finish() // Return, Enter
            default:
                recorder.press(keyCode: event.keyCode, modifiers: LocalKeyRecorderMonitor.modifiers(event),
                               isRepeat: event.isARepeat)
            }
        }
        monitor.onInterrupt = { recorder.cancel() }
        monitor.start(window: NSApp.keyWindow, keys: keys)
    }

    private func clear() {
        recorder?.clear()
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
                if state.leader != nil || state.chips != nil {
                    HStack(spacing: Spacing.compact) {
                        if let leader = state.leader {
                            KeyCap(text: leader)
                            Text("then").font(.callout).foregroundStyle(.secondary)
                        }
                        if let chips = state.chips {
                            KeyCap(text: chips)
                        }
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
