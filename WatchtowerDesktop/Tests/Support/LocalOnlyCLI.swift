import Foundation
import WatchtowerCore

/// `watchtower ai local`, played over a saved state: `set` changes it, asks or
/// fails, `status` reads it. A verb can be held open.
package final class LocalOnlyCLI: CLIRunnerProtocol, @unchecked Sendable {
    private let lock = NSLock()
    private let signal = StateSignal()
    private var recorded: [[String]] = []
    private var origins: [CLIOrigin] = []
    private var answers: [String: [Result<String, Error>]] = [:]
    private var held: Set<String> = []
    private var limits: [TimeInterval?] = []
    private var serverRefusal: String?

    package init() {}

    package var calls: [[String]] { lock.withLock { recorded } }
    package var modelOrigins: [CLIOrigin] { lock.withLock { origins } }
    package var timeouts: [TimeInterval?] { lock.withLock { limits } }
    package var sets: [[String]] { calls.filter { $0[4] == "set" }.map { Array($0.dropFirst(6)) } }

    /// The next answers of `verb`; the last one repeats.
    package func answer(_ verb: String, _ json: String...) {
        lock.withLock { answers[verb] = json.map { .success($0) } }
    }

    /// `code` -1: the runner gave up.
    package func fail(_ verb: String, stderr: String, code: Int32 = 1) {
        lock.withLock { answers[verb] = [.failure(CLIRunnerError.nonZeroExit(code: code, stderr: stderr))] }
    }

    /// Every `set --server` fails with `reason`; other changes do not.
    package func refuseServer(_ reason: String) { lock.withLock { serverRefusal = reason } }

    package func hold(_ verb: String) { lock.withLock { _ = held.insert(verb) } }
    package func release(_ verb: String) {
        lock.withLock { _ = held.remove(verb) }
        signal.changed()
    }

    package func untilCalled(_ verb: String, times: Int = 1) async {
        await signal.until { [self] in calls.filter { $0[4] == verb }.count >= times }
    }

    package func run(args: [String]) async throws -> Data {
        try CLIRunnerError.refuseModelCommand(Array(args.dropFirst(2)))
        return try await answered(args)
    }

    package func run(args: [String], timeout: TimeInterval) async throws -> Data {
        lock.withLock { limits.append(timeout) }
        return try await run(args: args)
    }

    package func runModel(args: [String], origin: CLIOrigin, timeout: TimeInterval?, stdin _: Data?) async throws -> Data {
        lock.withLock {
            origins.append(origin)
            limits.append(timeout)
        }
        return try await answered(args)
    }

    private func answered(_ args: [String]) async throws -> Data {
        let verb = args[4]
        let answer = lock.withLock { () -> Result<String, Error> in
            recorded.append(args)
            if let serverRefusal, args.contains(where: { $0.hasPrefix("--server=") }) {
                return .failure(CLIRunnerError.nonZeroExit(code: 1, stderr: "Error: \(serverRefusal)\n"))
            }
            guard var list = answers[verb], let first = list.first else { return .success("{}") }
            if list.count > 1 { list.removeFirst() }
            answers[verb] = list
            return first
        }
        signal.changed()
        // A cancelled call ends, as the real runner's child process does.
        await withTaskCancellationHandler {
            await signal.until { [self] in !lock.withLock { held.contains(verb) } }
        } onCancel: { [self] in
            release(verb)
        }
        try Task.checkCancellation()
        return Data(try answer.get().utf8)
    }
}
