import Foundation
import os
import WatchtowerCore

/// One streamed `watchtower` child: its stdout as raw chunks (finishing at
/// EOF), its exit once reaped, and a stop (SIGTERM to its process group,
/// idempotent).
struct CLIStreamedRun: Sendable {
    struct Exit: Equatable, Sendable {
        /// The exit status, or 128 + the signal for a killed child.
        let status: Int32
        /// Killed by a signal; a child can also exit with 128 or more by itself.
        var signaled = false
        /// When the child's own exit was noticed; nil when the runner does not say.
        var at: ContinuousClock.Instant?
        /// The size of the kept end of stderr (its last 8 KB), measured as decoded text.
        var stderrTailBytes = 0
        /// The errno of a failed wait: `status` is then not to be trusted.
        var waitErrno: Int32?
    }

    let output: AsyncStream<Data>
    /// The child's exit, once reaped and once its stderr is closed (a child
    /// of its own that holds stderr delays the answer, not `Exit.at`).
    let exit: @Sendable () async -> Exit
    let stop: @Sendable () -> Void
}

extension CLIStreamedRun {
    init(_ process: CodeCLIProcess) {
        self.init(
            output: process.output,
            exit: {
                let exit = await process.exitStatus
                return Exit(
                    status: exit.status, signaled: exit.signaled,
                    // After a failed wait `exitedAt` is when that failed: no exit was seen.
                    at: exit.waitErrno == nil ? process.exitedAt : nil,
                    stderrTailBytes: exit.stderr.utf8.count, waitErrno: exit.waitErrno
                )
            },
            stop: { process.terminateGroup() }
        )
    }
}

/// Starts a `watchtower` command whose stdout is read as it arrives. The
/// production conformer is `ProcessCLIRunner` over `CodeCLIProcess` (own
/// process group, always reaped); tests script it. Its one command, `workbench
/// review overview`, calls a model, so `origin` is required as on
/// `CLIRunnerProtocol.runModel` (#1886).
protocol CLIStreamingRunner {
    func stream(args: [String], origin: CLIOrigin) async throws -> CLIStreamedRun
}

extension ProcessCLIRunner: CLIStreamingRunner {
    func stream(args: [String], origin: CLIOrigin) async throws -> CLIStreamedRun {
        let process = try CodeCLIProcess.launch(
            executable: binaryPath, arguments: args,
            environment: origin.environment(await Constants.resolvedEnvironmentAsync())
        )
        return CLIStreamedRun(process)
    }
}

/// A streamed overview that ended without its envelope: killed, crashed, or
/// cut mid-line (tech spec §3.5, Review Focus 5). It says what the run did in
/// counts and times only, never content, a path or an argument (FILES-01).
///
/// Every time runs from the start of the launch, the environment lookup
/// included. `stdoutRead` and `exitNoticed` are when this process saw the two
/// events, on different threads: a small gap or a swapped order between them
/// means nothing.
struct ReviewStreamEnded: Error, Equatable, CustomDebugStringConvertible {
    /// The exit status, or 128 + the signal when `signaled`.
    let exitStatus: Int32
    let signaled: Bool
    /// The errno of a failed wait: the exit status is then not to be trusted.
    let waitErrno: Int32?
    let stdoutBytes: Int
    /// Lines that arrived with their newline, the unreadable ones included.
    let completeLines: Int
    let unreadableLines: Int
    /// The size of the kept end of stderr (its last 8 KB), measured as decoded text.
    let stderrTailBytes: Int
    /// The child was spawned: the lookup and the spawn itself are behind it.
    let launched: Duration
    /// The last of stdout was decoded here, at or after the pipe's EOF.
    let stdoutRead: Duration
    /// The child's own exit was noticed, at or after the exit; nil = not known.
    let exitNoticed: Duration?

    var debugDescription: String {
        var exit = signaled ? "killed by signal \(exitStatus - 128)" : "exit status \(exitStatus)"
        if let waitErrno { exit += ", wait failed (errno \(waitErrno))" }
        let noticed = exitNoticed.map { "after \(Self.milliseconds($0))" } ?? "at an unknown time"
        return "ReviewStreamEnded(\(exit), stdout \(stdoutBytes) bytes, \(completeLines) complete lines, "
            + "\(unreadableLines) unreadable, stderr tail \(stderrTailBytes) bytes, "
            + "launched after \(Self.milliseconds(launched)), stdout read to its end after \(Self.milliseconds(stdoutRead)), "
            + "exit noticed \(noticed))"
    }

    private static func milliseconds(_ duration: Duration) -> String {
        "\(duration.components.seconds * 1000 + duration.components.attoseconds / 1_000_000_000_000_000) ms"
    }
}

/// Fires the stop of a run that may not have started yet: a stop asked for
/// first is applied as soon as the run is there.
private final class StreamStopBox: @unchecked Sendable {
    private let lock = NSLock()
    private var stopRun: (@Sendable () -> Void)?
    private var stopped = false

    func set(_ stop: @escaping @Sendable () -> Void) {
        let now = lock.withLock { () -> Bool in
            if stopped { return true }
            stopRun = stop
            return false
        }
        if now { stop() }
    }

    func fire() {
        let stop = lock.withLock { () -> (@Sendable () -> Void)? in
            stopped = true
            defer { stopRun = nil }
            return stopRun
        }
        stop?()
    }
}

extension WorkbenchCLI {
    /// The Desktop waits this long for `review map`; the map's own budget is 20 s (tech spec §5).
    static let reviewMapTimeout: TimeInterval = 60

    /// The round's instant map (no AI, writes nothing): chapters in reading order, danger, lanes.
    func reviewMap(projectID: Int64, roundID: Int64) async throws -> ReviewEnvelope {
        try await review(["map", "--workbench", String(projectID), "--round", String(roundID)], timeout: Self.reviewMapTimeout)
    }

    /// The overview's streamed run as Desktop (`--caller desktop`): one event
    /// per complete line, the envelope last. `chapters` redoes those chapters
    /// and then the summary, `summaryOnly` the summary; neither = the
    /// full run. Ending the
    /// iteration (or cancelling its task) terminates the child's process
    /// group; a stream that ends without the envelope throws `ReviewStreamEnded`.
    /// No total time limit here: the caller watches for silence.
    func reviewOverviewStream(
        projectID: Int64,
        roundID: Int64,
        chapters: [String] = [],
        summaryOnly: Bool = false,
        now: @escaping @Sendable () -> ContinuousClock.Instant = { .now }
    ) -> AsyncThrowingStream<ReviewStreamEvent, Error> {
        var args = ["workbench", "review", "overview", "--workbench", String(projectID), "--round", String(roundID),
                    "--json", "--stream", "--caller", "desktop"]
        // `--chapter=K`: a key is never read as a flag.
        args += chapters.map { "--chapter=\($0)" }
        if summaryOnly { args.append("--summary") }
        let streamer = runner as? any CLIStreamingRunner
        let box = StreamStopBox()
        return AsyncThrowingStream { continuation in
            let producer = Task {
                guard let streamer else {
                    continuation.finish(throwing: CLIRunnerError.launchFailed(underlying: CocoaError(.featureUnsupported)))
                    return
                }
                do {
                    // The owner's overview: the review view they opened or its Generate.
                    let started = now()
                    let run = try await streamer.stream(args: args, origin: .owner)
                    let launched = now() - started
                    box.set(run.stop)
                    try await Self.pump(run, started: started, launched: launched, now: now, into: continuation)
                } catch {
                    continuation.finish(throwing: error)
                }
            }
            // Only a consumer that stopped reading stops the child; a stream that
            // finished has already reaped it.
            continuation.onTermination = { termination in
                guard case .cancelled = termination else { return }
                box.fire()
                producer.cancel()
            }
        }
    }

    private static let streamLog = Logger(subsystem: Constants.bundleID, category: "review")

    /// Decodes the run's stdout into events until EOF, then reaps it. Logs
    /// counts only (FILES-01): unreadable lines by reason and a cut last line.
    private static func pump(
        _ run: CLIStreamedRun,
        started: ContinuousClock.Instant,
        launched: Duration,
        now: @Sendable () -> ContinuousClock.Instant,
        into continuation: AsyncThrowingStream<ReviewStreamEvent, Error>.Continuation
    ) async throws {
        var decoder = ReviewOverviewStreamDecoder()
        var sawFinal = false
        var stdoutBytes = 0
        var completeLines = 0
        for await chunk in run.output {
            stdoutBytes += chunk.count
            for event in decoder.feed(chunk) {
                completeLines += 1 // the decoder gives one event per complete line
                if case .final = event { sawFinal = true }
                continuation.yield(event)
            }
        }
        let stdoutRead = now() - started
        let exit = await run.exit()
        let status = exit.status
        // An exit that is not 0 is logged even after the envelope (the outcome stays the envelope's).
        if status != 0 { streamLog.notice("review overview stream: exit status \(status, privacy: .public)") }
        let partial = decoder.hasPartialLine
        if !decoder.unreadable.isEmpty || partial {
            let counts = decoder.unreadable.sorted { $0.key < $1.key }.map { "\($0.key)=\($0.value)" }.joined(separator: " ")
            streamLog.notice(
                "review overview stream: unreadable lines \(counts, privacy: .public), cut last line \(partial, privacy: .public)"
            )
        }
        guard sawFinal else {
            throw ReviewStreamEnded(
                exitStatus: status, signaled: exit.signaled, waitErrno: exit.waitErrno,
                stdoutBytes: stdoutBytes, completeLines: completeLines,
                unreadableLines: decoder.unreadable.values.reduce(0, +),
                stderrTailBytes: exit.stderrTailBytes,
                launched: launched, stdoutRead: stdoutRead, exitNoticed: exit.at.map { $0 - started }
            )
        }
        continuation.finish()
    }
}
