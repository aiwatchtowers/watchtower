import Foundation
import WatchtowerCore

/// The link sheet of the Always-on host section (UI spec §2.3) over
/// `watchtower aoh accept --code <code> --json --stream` (Task 10): the owner
/// types the code the host printed, the stream reaches the host, shows the
/// four digits to check (`aoh_sas`), the owner's Link or Refuse goes to the
/// child's stdin (`{"confirm":…}`), and `aoh_done` says linked or why not.
/// A stream that ends without `aoh_done` reads as the host gone. Closing the
/// sheet stops the child; nothing is linked before both sides confirm
/// (Task 10 `TestAOHLinkCrashBeforeConfirmLeavesNoLink`).
///
/// Writers: `aoh.json` is written by `aoh accept` alone; this model only runs
/// it. One accept at a time: the hub answers a second one `busy`.
@MainActor
@Observable
final class AlwaysOnHostLinkModel: Identifiable {
    enum Step: Equatable {
        case code
        case connecting
        case sas(String)
        case linked
        /// The headline and, when there is one, what to do next.
        case refused(String, hint: String?)
    }

    // MARK: Copy (UI spec §2.3)

    nonisolated static let title = "Link an always-on host"
    nonisolated static let codeText = "On the host, run watchtower aoh link. It prints a link code — type it here."
    nonisolated static let codePlaceholder = "Link code"
    nonisolated static let connectingText = "Reaching the host…"
    nonisolated static let sasTitle = "Link this always-on host?"
    nonisolated static let sasText = "Check that the host shows the same code."
    nonisolated static let linkedTitle = "Linked the always-on host"
    nonisolated static let linkedText = "The host copies the workspace now — its row shows when it is ready. "
        + "Then allow background AI on the host: watchtower ai background allow."
    nonisolated static let wrongCode = "The code was wrong or has expired."
    nonisolated static let hostRefused = "The host refused the link."
    nonisolated static let hostGone = "The host stopped answering."
    nonisolated static let runLinkAgain = "Run watchtower aoh link on the host again."
    nonisolated static let continueTitle = "Continue"
    nonisolated static let cancelTitle = "Cancel"
    nonisolated static let linkTitle = "Link"
    nonisolated static let refuseTitle = "Refuse"
    nonisolated static let doneTitle = "Done"
    nonisolated static let tryAgainTitle = "Try Again"

    /// The sentence for a failed `aoh_done` (its `error` class and the CLI's `reason` line).
    nonisolated static func refusal(error: String, reason: String) -> Step {
        switch error {
        case "bad_code", "code_unusable": .refused(wrongCode, hint: runLinkAgain)
        case "refused": .refused(hostRefused, hint: nil)
        // The hub's catch-all class: mostly the host closing or going quiet
        // mid-link (§6), but also the relay refusing the link — its reason
        // follows the hint so that case is not hidden.
        case "failed", "":
            .refused(hostGone, hint: reason.isEmpty ? runLinkAgain : "\(runLinkAgain) \(sentence(reason))")
        default:
            .refused(reason.isEmpty ? hostGone : sentence(reason), hint: reason.isEmpty ? runLinkAgain : nil)
        }
    }

    nonisolated private static func sentence(_ reason: String) -> String {
        MobileHubCLI.reason(CLIRunnerError.nonZeroExit(code: 1, stderr: reason))
    }

    private(set) var step: Step = .code
    var code = ""
    /// The iCloud Mac's warning on the code to check (#2191): linking moves the Mac to Relay.
    let relayMoveWarning: String?

    var canContinue: Bool { !code.trimmingCharacters(in: .whitespaces).isEmpty }

    @ObservationIgnored private let streamer: (any AOHStreaming)?
    @ObservationIgnored private let onLinked: @MainActor () -> Void
    @ObservationIgnored private var session: HubPairSession?
    @ObservationIgnored private var reader: Task<Void, Never>?
    @ObservationIgnored private var generation = 0
    @ObservationIgnored private var answered = false
    @ObservationIgnored private var ownerRefused = false

    init(streamer: (any AOHStreaming)?, relayMoveWarning: String? = nil, onLinked: @escaping @MainActor () -> Void = {}) {
        self.streamer = streamer
        self.relayMoveWarning = relayMoveWarning
        self.onLinked = onLinked
    }

    /// Continue: runs `aoh accept` with the typed code.
    func submit() async {
        let typed = code.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !typed.isEmpty, step == .code else { return }
        stopSession()
        generation += 1
        let run = generation
        answered = false
        ownerRefused = false
        step = .connecting
        guard let streamer else {
            step = .refused(MobileHubCLI.reason(CLIRunnerError.binaryNotFound), hint: nil)
            return
        }
        let started: HubPairSession
        do {
            started = try await streamer.start(AlwaysOnHostCLI.acceptArgs(code: typed))
        } catch {
            if run == generation { step = .refused(MobileHubCLI.reason(error), hint: nil) }
            return
        }
        guard run == generation else {
            started.stop()
            return
        }
        session = started
        reader = Task { [weak self] in
            for await line in started.lines {
                guard let self, run == self.generation else { return }
                self.receive(line)
            }
            let failure = await started.failure()
            guard let self, run == self.generation else { return }
            self.streamEnded(failure)
        }
    }

    /// Link (true) or Refuse (false) on the code shown; a second click sends nothing.
    func confirm(_ ok: Bool) {
        guard case .sas = step, !answered, let session else { return }
        answered = true
        ownerRefused = !ok
        // The CLI passes the answer on and ends with `aoh_done`; the child
        // is not stopped here, so a refusal reaches the host too.
        session.send("{\"confirm\":\(ok)}")
        step = .connecting
    }

    nonisolated static let hostRefusedByOwner = "Not linked: the code was refused on this Mac."

    /// Try Again: back to the code field, the old code kept for editing.
    func tryAgain() {
        stopSession()
        generation += 1
        step = .code
    }

    /// The sheet closed: the stream stops.
    func cancel() {
        generation += 1
        stopSession()
    }

    /// One line of the stream (the design shots feed their own).
    func receive(_ text: String) {
        guard let line = AOHStreamLine.parse(text) else { return }
        switch line.event {
        case "aoh_sas":
            guard let sas = line.sas, !answered else { return }
            step = .sas(sas)
        case "aoh_done":
            if line.ok == true {
                finish(.linked)
                onLinked()
            } else {
                let error = line.error ?? ""
                finish(ownerRefused && error == "refused"
                    ? .refused(Self.hostRefusedByOwner, hint: nil) : Self.refusal(error: error, reason: line.reason ?? ""))
            }
        default:
            break
        }
    }

    /// The stream ended without `aoh_done`: the CLI's failure, else the host gone.
    func streamEnded(_ failure: String?) {
        switch step {
        case .linked, .refused, .code: return
        default: finish(failure.map { .refused($0, hint: nil) } ?? .refused(Self.hostGone, hint: Self.runLinkAgain))
        }
    }

    /// A last step: the child ends on its own after `aoh_done`; closing the sheet stops it.
    private func finish(_ last: Step) {
        step = last
    }

    private func stopSession() {
        reader?.cancel()
        reader = nil
        session?.stop()
        session = nil
    }
}
