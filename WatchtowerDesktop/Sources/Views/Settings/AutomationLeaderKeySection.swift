import AppKit
import SwiftUI
import WatchtowerCore

/// Settings › General "Automation leader key" (spec §3.2): the leader that
/// opens the key launcher from any app. **Record** takes the next key press
/// with its modifiers through a local key monitor (Esc cancels); a chord
/// without ⌘/⌃/⌥ or one Watchtower uses is refused with its message.
/// **Turn off** unregisters it. The "Automations" section of the General
/// form, shown only when the app registers hotkeys.
struct AutomationLeaderKeySection: View {
    @Environment(AppState.self) private var appState: AppState?

    var body: some View {
        if let keys = appState?.automationKeys {
            Section("Automations") {
                AutomationLeaderKeyRecorder(keys: keys)
            }
        }
    }
}

private struct AutomationLeaderKeyRecorder: View {
    let keys: LeaderHotKeyController

    @State private var recording = false
    @State private var error: KeySequenceError?
    @State private var monitor = LocalKeyRecorderMonitor()

    var body: some View {
        AutomationLeaderKeyContent(status: keys.leaderStatus, recording: recording, error: error,
                                   onRecord: record, onTurnOff: turnOff)
            .onDisappear(perform: stop)
    }

    /// The hotkeys are suspended while it records, so ⌥Space or ⌃⌥D reach it
    /// (and ⌃⌥D is refused as "Used by Watchtower"); a key repeat is ignored.
    private func record() {
        error = nil
        recording = true
        monitor.onKey = { event in
            guard !event.isARepeat else { return }
            let combo = KeyCombo(keyCode: UInt32(event.keyCode), modifiers: LocalKeyRecorderMonitor.modifiers(event))
            if event.keyCode == 53, combo.modifiers == 0 { // Esc
                stop()
                return
            }
            do throws(KeySequenceError) {
                try keys.setLeader(combo)
            } catch {
                self.error = error
            }
            stop()
        }
        monitor.onInterrupt = { recording = false }
        monitor.start(window: NSApp.keyWindow, keys: keys)
    }

    private func turnOff() {
        error = nil
        try? keys.setLeader(nil)
    }

    private func stop() {
        recording = false
        monitor.stop()
    }
}

/// The leader row as drawn: the combo (or "Off"), the line under the title
/// (the taken notice or a refusal in the warning tone), **Record** and **Turn off**.
struct AutomationLeaderKeyContent: View {
    static let title = "Automation leader key"
    static let caption = "Opens the launcher from any app; keys set on automation cards follow it."
    static let recordingHint = "Press the new leader · esc cancel"

    let status: LeaderStatus
    let recording: Bool
    let error: KeySequenceError?
    let onRecord: () -> Void
    let onTurnOff: () -> Void

    private var warning: String? { error?.message ?? status.settingsNotice }

    var body: some View {
        SettingRow(title: Self.title,
                   caption: recording ? Self.recordingHint : warning ?? Self.caption,
                   captionTone: !recording && warning != nil ? Tone.warning : nil) {
            HStack(spacing: Spacing.regular) {
                if let combo = status.combo {
                    KeyCap(text: combo.display)
                } else {
                    Text("Off").font(.callout).foregroundStyle(.secondary)
                }
                if !recording {
                    Button("Record", action: onRecord)
                    if status.combo != nil {
                        Button("Turn off", action: onTurnOff)
                    }
                }
            }
            .buttonStyle(.kitQuiet)
        }
    }
}
