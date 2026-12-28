import Foundation

/// Runs a `watchtower` verb that may be writing into the owner's folder. A
/// cancelled call asks the child to stop (`CLIStopGrace`) and returns only
/// once it is gone; `ProcessCLIRunner` waits without a bound and
/// `ProcessCLILineStream` alone kills at once.
package struct GracefulCLIRunner: CLIRunnerProtocol {
    private let stream: ProcessCLILineStream

    package init(stream: ProcessCLILineStream) {
        self.stream = stream
    }

    /// What Go needs to stop by itself after a SIGTERM: a cancelled git read
    /// or push ends within 1 s (`gitbin`'s `WaitDelay`), a folder write that
    /// has begun gets 5 s to finish (`workbenchgit`'s `stopGrace`), and the row
    /// it then writes may wait for the database's write lock. A git child has a process group
    /// of its own, so a hook that outlives the bound still ends by itself.
    package static let stopBound: Duration = .seconds(10)

    package static func makeDefault() -> Self? {
        guard let path = Constants.findCLIPath() else { return nil }
        return Self(stream: ProcessCLILineStream(binaryPath: path, stopGrace: CLIStopGrace(bound: stopBound)))
    }

    package func run(args: [String]) async throws -> Data {
        try await output(args, stdin: nil)
    }

    package func run(args: [String], stdin: Data) async throws -> Data {
        try await output(args, stdin: stdin)
    }

    private func output(_ args: [String], stdin: Data?) async throws -> Data {
        try CLIRunnerError.refuseModelCommand(args)
        try Task.checkCancellation()
        let session = stream.oneShot(args: args, stdin: stdin)
        var lines: [String] = []
        // Cancelling this task ends the loop at once and asks the child to stop.
        for try await line in session.lines { lines.append(line) }
        await session.waitForExit()
        try Task.checkCancellation()
        return Data(lines.joined(separator: "\n").utf8)
    }

    package func runModel(
        args: [String], origin: CLIOrigin, timeout: TimeInterval?, stdin: Data?
    ) async throws -> Data {
        try await ProcessCLIRunner(binaryPath: stream.binaryPath)
            .runModel(args: args, origin: origin, timeout: timeout, stdin: stdin)
    }
}
