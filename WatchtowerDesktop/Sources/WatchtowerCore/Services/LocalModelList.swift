import Foundation

/// `watchtower ai local models --json`: the tested models, judged for this Mac
/// by the CLI, and what Ollama answered.
package struct LocalModelList: Decodable, Equatable, Sendable {
    package struct Model: Decodable, Equatable, Identifiable, Sendable {
        package let name: String
        package let tag: String
        package let line: String
        package let downloadGB: Int
        package let minMemoryGB: Int
        package let minServer: String
        /// For the sentence about too little space only: `fitsDisk` decides.
        package let needsFreeGB: Int
        package let installed: Bool
        package let fitsMemory: Bool
        package let fitsDisk: Bool
        package let needsNewerServer: Bool
        package let recommended: Bool

        package var id: String { tag }

        private enum CodingKeys: String, CodingKey {
            case name, tag, line, installed, recommended
            case downloadGB = "download_gb"
            case minMemoryGB = "min_memory_gb"
            case minServer = "min_server"
            case needsFreeGB = "needs_free_gb"
            case fitsMemory = "fits_memory"
            case fitsDisk = "fits_disk"
            case needsNewerServer = "needs_newer_server"
        }
    }

    package let models: [Model]
    /// ready, refused, slow, invalid or elsewhere; "" when the CLI did not ask,
    /// as local AI is forbidden or no model fits the memory.
    package let serverState: String
    /// Why it is not ready.
    package let serverText: String
    /// With invalid: what answers at `server` is not Ollama.
    package let otherProgram: Bool
    /// Ollama's; "" when it could not be read.
    package let version: String
    package let server: String
    package let memoryGB: Int
    package let freeGB: Int
    /// The organization allows local AI.
    package let allowed: Bool

    package var isReady: Bool { serverState == "ready" }

    private enum CodingKeys: String, CodingKey {
        case models, version, server, allowed
        case serverState = "server_state"
        case serverText = "server_text"
        case otherProgram = "other_program"
        case memoryGB = "memory_gb"
        case freeGB = "free_gb"
    }
}

/// The one model download of this Mac: a line of `ai local pull --json`, and
/// `download` in `ai local status --json`. `error` may hold a path or a URL:
/// for the screen, never for a log.
package struct PullLine: Decodable, Equatable, Sendable {
    package var id: String
    /// The tag.
    package var model: String
    /// Only in the status.
    package var name: String?
    /// running, done, failed or cancelled; in the status running, stopped or
    /// failed.
    package var state: String
    /// Bytes.
    package var done: Int64
    package var total: Int64
    package var error: String
    /// offline, stalled, policy, server or other; only `other` is Ollama's words.
    package var errorKind: String

    package init(
        id: String, model: String, name: String? = nil, state: String, done: Int64, total: Int64, error: String, errorKind: String
    ) {
        self.id = id
        self.model = model
        self.name = name
        self.state = state
        self.done = done
        self.total = total
        self.error = error
        self.errorKind = errorKind
    }

    private enum CodingKeys: String, CodingKey {
        case id, model, name, state, done, total, error
        case errorKind = "error_kind"
    }
}

/// `ai local pull` ended without success. `text`: its last words on stderr, ""
/// when the last line it printed says why, or when it was killed.
package struct LocalModelPullEnded: Error, Equatable {
    package let text: String

    package init(text: String) { self.text = text }
}

/// Runs `ai local pull`, one at a time.
@MainActor
package protocol LocalModelPulling: AnyObject {
    /// A line at least once a second; throws `LocalModelPullEnded` after a
    /// download that is not done.
    func start(model: String) -> AsyncThrowingStream<PullLine, Error>
    /// Ends the process, which leaves the download stopped, not cancelled.
    func stop()
}

/// Ollama's own app; one from Homebrew has none.
@MainActor
package protocol LocalServerAppProviding {
    var isInstalled: Bool { get }
    /// False when macOS could not open it.
    func open() async -> Bool
    func openSite()
}
