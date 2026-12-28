import Foundation
import WatchtowerCore

/// `watchtower ai local pull <model> --json` as a child process in a group of
/// its own. The download belongs to that worker: when it ends, or the app does,
/// the download is stopped and can go on later; only `pull --cancel` cancels
/// it. Nothing is logged: a line's error may hold a path or a URL.
@MainActor
final class LocalModelPullStreamer: LocalModelPulling {
    private let binaryPath: @Sendable () -> String?
    private let configPath: () -> String
    /// The current child's stop, also before it has started.
    private var current: StreamStopBox?

    init(binaryPath: @escaping @Sendable () -> String?, configPath: @escaping () -> String) {
        self.binaryPath = binaryPath
        self.configPath = configPath
    }

    deinit { current?.fire() }

    func start(model: String) -> AsyncThrowingStream<PullLine, Error> {
        stop()
        let box = StreamStopBox()
        current = box
        let args = ["--config", configPath(), "ai", "local", "pull", model, "--json"]
        let binaryPath = binaryPath
        return AsyncThrowingStream { continuation in
            let producer = Task.detached {
                do {
                    guard let binary = binaryPath() else { throw CLIRunnerError.binaryNotFound }
                    let process = try CodeCLIProcess.launch(
                        executable: binary, arguments: args, environment: await Constants.resolvedEnvironmentAsync())
                    box.set { process.terminateGroup() }
                    var decoder = CodeJSONLineDecoder<PullLine>()
                    for await chunk in process.output {
                        for line in decoder.feed(chunk) { continuation.yield(line) }
                    }
                    for line in decoder.finish() { continuation.yield(line) }
                    let exit = await process.exitStatus
                    guard !exit.succeeded else { return continuation.finish() }
                    let isSilent = exit.stderr.allSatisfy(\.isWhitespace)
                    let failure = CLIRunnerError.nonZeroExit(code: exit.status, stderr: exit.stderr)
                    continuation.finish(throwing: LocalModelPullEnded(text: isSilent ? "" : LocalOnlySettingsModel.reason(failure)))
                } catch {
                    continuation.finish(throwing: error)
                }
            }
            // A download that nobody reads any more is stopped too.
            continuation.onTermination = { termination in
                guard case .cancelled = termination else { return }
                box.fire()
                producer.cancel()
            }
        }
    }

    func stop() {
        current?.fire()
        current = nil
    }
}
