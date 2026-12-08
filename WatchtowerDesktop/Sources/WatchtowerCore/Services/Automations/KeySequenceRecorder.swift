import Foundation
import Observation

/// Whether the leader hotkey is live.
package enum LeaderStatus: Equatable, Sendable {
    case active(KeyCombo)
    /// `RegisterEventHotKey` failed: another app holds the combo.
    case taken(KeyCombo)
    /// Not registered: Watchtower or macOS uses the combo (a menu item may
    /// hold the default ⌥Space).
    case refused(KeyCombo, KeySequenceError)
    case off

    /// The card Keys row's line when the launcher cannot be opened; nil while the leader works.
    package var keysRowNotice: String? {
        switch self {
        case .active: nil
        case let .taken(combo): "\(combo.display) is taken by another app — change the leader in Settings"
        case let .refused(combo, error): "\(combo.display) is \(error.lowercasedMessage) — change the leader in Settings"
        case .off: "The leader key is off — turn it on in Settings"
        }
    }

    /// The Settings leader row's line; nil unless the combo is taken or refused.
    package var settingsNotice: String? {
        switch self {
        case .taken: "Taken by another app — record another"
        case let .refused(_, error): "\(error.message) — record another"
        case .active, .off: nil
        }
    }

    /// The combo, set and on (registered or not); nil when off.
    package var combo: KeyCombo? {
        switch self {
        case let .active(combo), let .taken(combo), let .refused(combo, _): combo
        case .off: nil
        }
    }
}

/// Records an automation's key sequence on its card (spec §3.2, D14): up to
/// three letter or digit keys by key code (US labels whatever the layout),
/// ended by ↩, the third key or a pause of `pause` with no key (on the
/// injected clock); Esc cancels. A key that is not a letter or digit, or a
/// sequence that clashes with another automation's, is refused with its
/// message and nothing is saved.
@MainActor
@Observable
package final class KeySequenceRecorder {
    package static let defaultPause: Duration = .milliseconds(1500)

    package private(set) var isRecording = false
    /// US labels pressed so far (or the refused attempt, shown with `error`).
    package private(set) var keys = ""
    package private(set) var error: KeySequenceError?
    /// The pause timer: tests await it after advancing the clock.
    @ObservationIgnored package private(set) var pauseTask: Task<Void, Never>?

    @ObservationIgnored private let automationID: Int64
    @ObservationIgnored private let sequences: AutomationKeySequences
    @ObservationIgnored private let names: () -> [Int64: String]
    @ObservationIgnored private let sleep: @Sendable (Duration) async throws -> Void
    @ObservationIgnored private let pause: Duration

    package init(
        automationID: Int64,
        sequences: AutomationKeySequences,
        names: @escaping () -> [Int64: String],
        clock: some Clock<Duration> = ContinuousClock(),
        pause: Duration = defaultPause
    ) {
        self.automationID = automationID
        self.sequences = sequences
        self.names = names
        self.pause = pause
        sleep = { try await clock.sleep(for: $0) }
    }

    /// **Record**: clears the last refusal and listens.
    package func start() {
        stopTimer()
        keys = ""
        error = nil
        isRecording = true
    }

    /// A key event from the recorder's monitor: a repeat is ignored, an
    /// unmodified Esc cancels, an unmodified ↩ (or Enter) finishes; anything
    /// else is a press — a modified ↩ is refused like any chord, saving nothing.
    package func handle(keyCode: UInt16, modifiers: UInt32, isRepeat: Bool) {
        guard !isRepeat else { return }
        switch (keyCode, modifiers) {
        case (53, 0): cancel()
        case (36, 0), (76, 0): finish()
        default: press(keyCode: keyCode, modifiers: modifiers)
        }
    }

    /// A key press while recording, by key code with its Carbon modifiers:
    /// a key that is not a letter or digit, or one held with ⌘/⌃/⌥, ends
    /// recording refused (never saved as the plain key). A key repeat is ignored.
    package func press(keyCode: UInt16, modifiers: UInt32 = 0, isRepeat: Bool = false) {
        guard isRecording, !isRepeat else { return }
        let chord = KeyCombo(keyCode: UInt32(keyCode), modifiers: modifiers)
        guard !chord.hasCommandControlOrOption, let label = PhysicalKey.label(keyCode: keyCode) else {
            stopTimer()
            isRecording = false
            keys = chord.display
            error = .notLetterOrDigit
            return
        }
        keys.append(label)
        if keys.count >= AutomationKeySequences.maxLength {
            finish()
            return
        }
        restartTimer()
    }

    /// ↩ or the pause: saves what was pressed (nothing pressed saves nothing).
    package func finish() {
        guard isRecording else { return }
        stopTimer()
        isRecording = false
        guard !keys.isEmpty else { return }
        do throws(KeySequenceError) {
            try sequences.set(keys, for: automationID, names: names())
            keys = ""
        } catch {
            self.error = error
        }
    }

    /// Esc: nothing is saved.
    package func cancel() {
        stopTimer()
        isRecording = false
        keys = ""
        error = nil
    }

    /// **Clear**: the automation's sequence is removed.
    package func clear() {
        cancel()
        try? sequences.set(nil, for: automationID, names: [:])
    }

    private func restartTimer() {
        stopTimer()
        let sleep = self.sleep
        let pause = self.pause
        pauseTask = Task { [weak self] in
            do { try await sleep(pause) } catch { return }
            self?.finish()
        }
    }

    private func stopTimer() {
        pauseTask?.cancel()
        pauseTask = nil
    }
}

/// What a card's Keys row shows (mockup "Keys row" states), derived from
/// the stored sequence, the recorder and the leader.
package struct AutomationKeysRowState: Equatable, Sendable {
    package enum Notice: Equatable, Sendable {
        case hint(String)
        case warning(String)
    }

    /// The keys as chips, space-separated ("w r"); nil shows none.
    package var chips: String?
    /// "⌥Space" before "then", only while the leader works and a sequence is set.
    package var leader: String?
    package var isRecording: Bool
    package var notice: Notice?
    package var canClear: Bool

    package static let recordingHint = "Press up to 3 keys · ↩ done · esc cancel"

    package init(chips: String?, leader: String?, isRecording: Bool, notice: Notice?, canClear: Bool) {
        self.chips = chips
        self.leader = leader
        self.isRecording = isRecording
        self.notice = notice
        self.canClear = canClear
    }

    package static func make(
        sequence: String?,
        conflict: KeySequenceError?,
        recording: Bool,
        recorded: String,
        error: KeySequenceError?,
        leader: LeaderStatus
    ) -> Self {
        if recording {
            return Self(chips: spaced(recorded) + " ▏", leader: nil, isRecording: true,
                        notice: .hint(recordingHint), canClear: false)
        }
        if let error {
            let chips = error == .notLetterOrDigit ? recorded : spaced(recorded)
            return Self(chips: chips.isEmpty ? nil : chips, leader: nil, isRecording: false,
                        notice: .warning(error.message), canClear: sequence != nil)
        }
        guard let sequence else {
            return Self(chips: nil, leader: nil, isRecording: false,
                        notice: leader.keysRowNotice.map(Notice.warning), canClear: false)
        }
        let notice = conflict.map { Notice.warning($0.message) } ?? leader.keysRowNotice.map(Notice.warning)
        let leaderText = conflict == nil && leader.keysRowNotice == nil ? leader.combo?.display : nil
        return Self(chips: spaced(sequence), leader: leaderText, isRecording: false, notice: notice, canClear: true)
    }

    private static func spaced(_ keys: String) -> String {
        keys.map(String.init).joined(separator: " ")
    }
}
