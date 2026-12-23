import Foundation
import Observation

/// The process seam of `DatabaseRestoreCenter`.
package protocol DatabaseRestoreCLI: Sendable {
    /// `db encrypt --restore-plaintext --json`: its answer line on every
    /// outcome, refusals included; throws when there is no line (the CLI
    /// could not start, or died without one).
    func restorePlaintext() async throws -> RestoreAnswer
}

/// The key screen's Restore Unencrypted Copy… (spec §6.3.1, §6.5, R13): the
/// confirm, then the CLI in a task the center owns, so a restore that is
/// running survives the screen (AppState owns the center). Done, or the key
/// opens the file after all (`key_works`), the launch's database steps run
/// again (`reopen`, Try Again's path); any other refusal or failure keeps
/// the screen with the CLI's sentence under the buttons, or, when the CLI
/// gave none, `DatabaseEncryptionCopy.commandFailedLine` (the details are
/// logged, never shown; ask #1303). Nothing here
/// writes a file: only Go does.
@MainActor @Observable
package final class DatabaseRestoreCenter {
    package enum Phase: Equatable {
        case idle
        /// The confirm shows.
        case confirming
        /// The CLI runs, then the launch's steps: "Restoring…", the buttons
        /// disabled.
        case restoring
    }

    package private(set) var phase = Phase.idle
    /// The last refusal's or failure's sentence; nil after a new restore
    /// starts or `clearError()`.
    package private(set) var errorLine: String?
    /// The running restore, kept so tests can await it.
    @ObservationIgnored package private(set) var running: Task<Void, Never>?
    /// Re-runs the launch's database steps (`retryDatabaseKeyOpen`).
    @ObservationIgnored package var reopen: @MainActor () async -> Void = {}

    /// The app is quitting: a restore that ends now reopens nothing.
    @ObservationIgnored private var quitRequested = false
    /// The CLI call while it runs; the quit cancels it.
    @ObservationIgnored private var cliCall: Task<RestoreAnswer, any Error>?
    @ObservationIgnored private let cli: any DatabaseRestoreCLI
    @ObservationIgnored private let log: @Sendable (String) -> Void

    /// `phase` and `errorLine` start a design shot in that state; the app
    /// starts idle.
    package init(
        cli: any DatabaseRestoreCLI,
        log: @escaping @Sendable (String) -> Void,
        phase: Phase = .idle,
        errorLine: String? = nil
    ) {
        self.cli = cli
        self.log = log
        self.phase = phase
        self.errorLine = errorLine
    }

    package var isRestoring: Bool { phase == .restoring }
    package var isConfirming: Bool { phase == .confirming }

    /// Restore Unencrypted Copy…: shows the confirm.
    package func askToRestore() {
        guard phase == .idle else { return }
        phase = .confirming
    }

    /// The confirm's Cancel (or Escape).
    package func cancelConfirm() {
        guard phase == .confirming else { return }
        phase = .idle
    }

    /// The confirm's Restore: runs the CLI in a task the center owns.
    package func confirmRestore() {
        guard phase == .confirming else { return }
        phase = .restoring
        errorLine = nil
        running = Task { [weak self] in await self?.restore() }
    }

    /// The quit hook: cancels a running CLI call, whose child ends (SIGTERM,
    /// then SIGKILL; resumed from its marker at the next launch), and
    /// returns once it has. Nothing reopens afterwards; a reopen already
    /// running is the launch steps', which the quit hook ends itself.
    package func terminateForQuit() async {
        quitRequested = true
        guard let cliCall else { return }
        cliCall.cancel()
        _ = try? await cliCall.value
    }

    /// Try Again and a screen that went away drop the old sentence.
    package func clearError() {
        errorLine = nil
    }

    private func restore() async {
        defer {
            phase = .idle
            running = nil
        }
        let answer: RestoreAnswer
        guard !quitRequested else { return }
        let call = Task { [cli] in try await cli.restorePlaintext() }
        cliCall = call
        defer { cliCall = nil }
        do {
            answer = try await call.value
        } catch where quitRequested {
            log("DB restore of the unencrypted copy stopped by quit; the next launch resumes it")
            return
        } catch {
            log("DB restore of the unencrypted copy did not run: \(error.localizedDescription)")
            errorLine = DatabaseEncryptionCopy.commandFailedLine
            return
        }
        guard !quitRequested else {
            log("DB restore ended during quit (restored: \(answer.restored)); nothing reopens")
            return
        }
        if answer.restored {
            log("DB restore: the unencrypted copy is back (\(answer.setAside.joined(separator: ", ")) set aside)")
            await reopen()
            return
        }
        let code = answer.error ?? .unknown
        log("DB restore refused (\(code.rawValue)): \(answer.message ?? "no message")")
        if code == .keyWorks {
            // The key opens the file now: the normal path finishes the
            // encryption, and the check no longer offers the restore.
            await reopen()
            return
        }
        errorLine = answer.message ?? DatabaseEncryptionCopy.commandFailedLine
    }
}
