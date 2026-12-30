import Foundation

/// The Watchtower browser of connect runs, as a connect session uses it
/// (own browser spec): the app's browser host and the CLI's two connect
/// verbs. A run's browser is known by its number, new for every run.
package protocol ConnectBrowserRuns: AnyObject, Sendable {
    /// Announces the run and its token, before any process of the run starts.
    /// `agent` is what the browser's own pages call who works in it.
    @MainActor func register(run: Int64, token: String, agent: String)
    /// The assistant gives the browser back; it stays open for the owner.
    @MainActor func retire(run: Int64)
    /// The run is over: its browser closes. `onEnded` is not called for it.
    @MainActor func end(run: Int64)
    /// A secret card is open: the browser is hidden and takes no command.
    @MainActor func seal(run: Int64)
    @MainActor func unseal(run: Int64)
    /// `handler` runs when the run's browser ends without `end(run:)`. It may
    /// run inside any call above, before that call returned.
    @MainActor func onEnded(run: Int64, _ handler: @escaping @MainActor () -> Void)
    /// Installs the service's grant and opens the browser (`browser connect-grant`).
    func grant(run: Int64, token: String, service: String) async throws -> ConnectGrantOutcome
    /// What the Start line names (`browser connect-hosts`).
    func hosts(service: String) async throws -> ConnectStartInfo
}

package struct ConnectGrantOutcome: Equatable, Sendable {
    /// The owner's Chrome logins could not be taken; the browser works without them.
    package let chromeFailed: Bool

    package init(chromeFailed: Bool) {
        self.chromeFailed = chromeFailed
    }
}

/// What the owner consents to with Start.
package struct ConnectStartInfo: Equatable, Sendable {
    /// The sites the browser may open.
    package let hosts: [String]
    /// The owner's Chrome logins will be used.
    package let chrome: Bool

    package init(hosts: [String], chrome: Bool) {
        self.hosts = hosts
        self.chrome = chrome
    }
}

/// The CLI side of a connect run's browser (Go `cmd/browser_connect*.go`):
/// argv, environment and answers. The run's number and token go by the
/// environment only, never in argv.
package enum ConnectBrowserCLI {
    package static let hostsBudget: Duration = .seconds(5)
    package static let grantBudget: Duration = .seconds(120)

    /// The CLI said no: a non-zero exit, or `granted` false. An answer that is
    /// not its JSON throws `DecodingError` instead. It carries no output:
    /// nothing of the run reaches a log or the panel through it.
    package struct Refused: Error, Equatable {
        package let exitCode: Int32
    }

    package struct TimedOut: Error {}

    package static func hostsArgs(service: String) -> [String] {
        ["browser", "connect-hosts", "--service", service]
    }

    package static func grantArgs(service: String) -> [String] {
        ["browser", "connect-grant", "--service", service]
    }

    /// Added to the app's own environment.
    package static func grantEnvironment(run: Int64, token: String) -> [String: String] {
        [ConnectWire.browserEnv: String(run), ConnectWire.tokenEnv: token]
    }

    package static func seconds(_ budget: Duration) -> TimeInterval { TimeInterval(budget.components.seconds) }

    package static func startInfo(_ result: CLICapturedResult) throws -> ConnectStartInfo {
        // A nil Go slice arrives as null.
        struct Answer: Decodable { let hosts: [String]?; let chrome: Bool }
        let answer = try decode(Answer.self, result)
        return ConnectStartInfo(hosts: answer.hosts ?? [], chrome: answer.chrome)
    }

    package static func grantOutcome(_ result: CLICapturedResult) throws -> ConnectGrantOutcome {
        struct Answer: Decodable {
            let granted: Bool
            let chromeFailed: Bool
            enum CodingKeys: String, CodingKey {
                case granted
                case chromeFailed = "chrome_failed"
            }
        }
        let answer = try decode(Answer.self, result)
        guard answer.granted else { throw Refused(exitCode: result.exitCode) }
        return ConnectGrantOutcome(chromeFailed: answer.chromeFailed)
    }

    private static func decode<T: Decodable>(_ type: T.Type, _ result: CLICapturedResult) throws -> T {
        guard result.exitCode == 0 else { throw Refused(exitCode: result.exitCode) }
        return try JSONDecoder().decode(type, from: result.stdout)
    }

    /// Runs `job` for at most `budget`. The caller goes on at the time-out,
    /// or when its own task is cancelled, even if the job ends later; the job
    /// is cancelled (its process ended) and its late answer is dropped.
    package static func bounded<T: Sendable>(
        _ budget: Duration,
        sleep: @escaping @Sendable (Duration) async throws -> Void,
        _ job: @escaping @Sendable () async throws -> T
    ) async throws -> T {
        let (answers, first) = AsyncStream.makeStream(of: Result<T, any Error>.self, bufferingPolicy: .bufferingOldest(1))
        let work = Task {
            do {
                first.yield(.success(try await job()))
            } catch {
                first.yield(.failure(error))
            }
        }
        let timer = Task {
            guard (try? await sleep(budget)) != nil else { return }
            first.yield(.failure(TimedOut()))
        }
        defer {
            work.cancel()
            timer.cancel()
        }
        for await answer in answers { return try answer.get() }
        throw CancellationError()
    }
}
