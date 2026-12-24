import Foundation
import Observation

/// `watchtower ai local status --json`: what stays on this Mac and whether the
/// local model can run. The CLI makes the checks and writes `text`, the whole
/// status line; the screen has no rules of its own.
package struct LocalOnlyStatus: Decodable, Equatable, Sendable {
    package var state: String
    package var text: String
    package var skippedWeek = 0
    /// Installed on this Mac; cloud models are left out.
    package var models: [String] = []
    package var enabled = true
    package var sources: [String] = []
    package var model = ""
    package var server = ""
    package var onBattery = false
    /// The organization allows local AI.
    package var allowed = true

    private enum CodingKeys: String, CodingKey {
        case state, text, models, enabled, sources, model, server, allowed
        case skippedWeek = "skipped_week"
        case onBattery = "on_battery"
    }

    package var isReady: Bool { state == "ready" }
    /// Off, and the organization forbids turning it on: nothing can be changed.
    package var isLocked: Bool { !allowed && !enabled }

    package var skippedLine: String? {
        guard enabled, skippedWeek > 0 else { return nil }
        return skippedWeek == 1 ? "1 item skipped this week" : "\(skippedWeek) items skipped this week"
    }

    /// The model menu's choices: the installed ones, and the chosen one even
    /// when it is not among them.
    package var modelChoices: [String] {
        model.isEmpty || models.contains(model) ? models : [model] + models
    }

    /// Whether the owner may make this change now. Under a policy that forbids
    /// local AI only taking protection away is left; the CLI refuses the rest.
    package func allows(_ change: LocalOnlyChange) -> Bool {
        switch change {
        case .enabled(true): allowed && !model.isEmpty
        case .enabled(false): true
        case .source(_, false), .onBattery(false): enabled
        case .source(_, true), .onBattery(true): enabled && allowed
        case .model, .server: allowed
        }
    }
}

/// One change on the screen, written at once by `watchtower ai local set`.
package enum LocalOnlyChange: Equatable, Sendable {
    case enabled(Bool)
    case source(String, Bool)
    case model(String)
    case server(String)
    case onBattery(Bool)

    /// Takes protection away: never held up by an address still being typed.
    var turnsOff: Bool {
        switch self {
        case let .enabled(on), let .source(_, on), let .onBattery(on): !on
        case .model, .server: false
        }
    }

    var args: [String] {
        switch self {
        case .enabled(let on): ["--enabled=\(on)"]
        case let .source(id, on): [on ? "--add-source" : "--remove-source", id]
        case .model(let name): ["--model=\(name)"]
        case .server(let url): ["--server=\(url)"]
        case .onBattery(let on): ["--on-battery=\(on)"]
        }
    }
}

package enum LocalOnlyCopy {
    package static let title = "On This Mac Only"
    package static let mainSwitch = "Process selected data on this Mac only"
    package static let model = "Local model"
    package static let chooseModel = "Choose a model"
    package static let chooseModelFirst = "Choose a local model first"
    package static let server = "Local server"
    package static let onBattery = "Run on battery power"
    package static let test = "Test"
    package static let confirmTitle = "Waiting work will go to Claude or Codex."
    package static let turnOff = "Turn Off"
    package static let cancel = "Cancel"
    /// `ai.local_only.sources`, in display order.
    package static let sources = [("slack", "Slack"), ("email", "Email"), ("meetings", "Meetings")]
}

/// The On This Mac Only section. The app owns it, so a write or a test under
/// way outlives the Settings window. What it shows is what the CLI last read
/// from the file, also after a failed write.
@MainActor
@Observable
package final class LocalOnlySettingsModel {
    /// A change that would send waiting work to the cloud, not written yet.
    package struct Confirmation: Equatable, Sendable {
        let args: [String]
        /// How much waiting work the owner is asked about. If more waits by
        /// the time of the answer, the CLI asks again.
        let waiting: Int
    }

    package private(set) var status: LocalOnlyStatus?
    /// A change is being written and read back: the controls are off, so two
    /// quick clicks cannot be written in the wrong order.
    package private(set) var isSaving = false
    package private(set) var isTesting = false
    /// The last call's failure; a failed read or write.
    package private(set) var errorLine: String?
    /// The server field's text while it differs from the saved address.
    package var serverDraft: String?
    package var confirmation: Confirmation?

    /// A failed test, shown while the state it was made in lasts.
    private var failedTest: (text: String, state: String?)?
    /// Counts reads and writes: a read that a later one overtook is dropped.
    @ObservationIgnored private var generation = 0
    /// Counts saved changes: a test of the settings before one is dropped.
    @ObservationIgnored private var changes = 0
    @ObservationIgnored private let makeRunner: @Sendable () -> any CLIRunnerProtocol
    @ObservationIgnored private let configPath: () -> String
    @ObservationIgnored private let onSaved: () -> Void

    package init(
        makeRunner: @escaping @Sendable () -> any CLIRunnerProtocol, configPath: @escaping () -> String, onSaved: @escaping () -> Void = {}
    ) {
        self.makeRunner = makeRunner
        self.configPath = configPath
        self.onSaved = onSaved
    }

    /// The status line: a failed test's reason while it still applies, else
    /// the state's.
    package var line: (text: String, isReady: Bool) {
        if let failedTest, failedTest.state == status?.state { return (failedTest.text, false) }
        return (status?.text ?? "", status?.isReady ?? false)
    }

    package func refresh() async {
        guard !isSaving else { return } // the write reads back itself
        await read(clearsError: true)
    }

    private func read(clearsError: Bool) async {
        generation += 1
        let mine = generation
        do {
            let data = try await makeRunner().run(args: command("status"))
            let read = try JSONDecoder().decode(LocalOnlyStatus.self, from: data)
            guard mine == generation else { return }
            status = read
            if clearsError { errorLine = nil }
        } catch {
            guard mine == generation else { return }
            status = nil // what is saved is not known, so nothing is claimed
            errorLine = Self.reason(error)
        }
    }

    /// Writes `change`, or asks first (`confirmation`) when the CLI answers
    /// that waiting work would go to the cloud.
    package func change(_ change: LocalOnlyChange) async {
        var args = change.args
        if !change.turnsOff, let typed = unsavedServer, change != .server(typed) { args += LocalOnlyChange.server(typed).args }
        await write(args)
    }

    /// Saves the typed address, if it is not the saved one.
    package func commitServer() async {
        guard let typed = unsavedServer else {
            serverDraft = nil
            return
        }
        await change(.server(typed))
    }

    package func confirm(_ asked: Confirmation) async {
        confirmation = nil
        await write(asked.args, confirmed: asked.waiting)
    }

    private var unsavedServer: String? {
        guard let typed = serverDraft?.trimmingCharacters(in: .whitespacesAndNewlines), typed != status?.server else { return nil }
        return typed
    }

    private struct SetAnswer: Decodable {
        let saved: Bool
        let waiting: Int
    }

    private func write(_ args: [String], confirmed: Int? = nil) async {
        guard !isSaving else { return }
        isSaving = true
        defer { isSaving = false }
        errorLine = nil
        do {
            let allowed = confirmed.map { ["--confirm-waiting", String($0)] } ?? []
            let data = try await makeRunner().run(args: command("set") + args + allowed)
            let answer = try JSONDecoder().decode(SetAnswer.self, from: data)
            if answer.saved {
                changes += 1
                failedTest = nil
                if args.contains(where: { $0.hasPrefix("--server=") }) { serverDraft = nil }
                onSaved()
            } else {
                confirmation = Confirmation(args: args, waiting: answer.waiting)
            }
        } catch {
            errorLine = Self.reason(error)
        }
        await read(clearsError: false)
    }

    private struct TestAnswer: Decodable {
        let ok: Bool
        let text: String
    }

    /// Runs one made-up prompt on the local model.
    package func test() async {
        guard !isTesting else { return }
        isTesting = true
        defer { isTesting = false }
        failedTest = nil
        errorLine = nil
        let before = changes
        var failure: String?
        do {
            let data = try await makeRunner().runModel(args: command("test"), origin: .owner, timeout: nil, stdin: nil)
            let answer = try JSONDecoder().decode(TestAnswer.self, from: data)
            failure = answer.ok ? nil : answer.text
        } catch {
            failure = Self.reason(error)
        }
        guard before == changes, !isSaving else { return }
        await read(clearsError: true) // the model is loaded now, so its context is known
        if let failure, before == changes { failedTest = (failure, status?.state) }
    }

    private func command(_ verb: String) -> [String] {
        ["--config", configPath(), "ai", "local", verb, "--json"]
    }

    /// The CLI's own words: stderr's last line without cobra's "Error: ".
    private static func reason(_ error: Error) -> String {
        guard case let CLIRunnerError.nonZeroExit(code, stderr) = error else { return error.localizedDescription }
        let text = InboxFoldersCLI.lastLine(stderr)
        if text.isEmpty { return "watchtower exited with code \(code)" }
        return text.hasPrefix("Error: ") ? String(text.dropFirst("Error: ".count)) : text
    }
}
