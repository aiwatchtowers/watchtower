import Foundation

/// Settings → Profile → assistant connectors (#737, spec D2): the account's
/// connectors as the main chat's last session listed them (`watchtower chat
/// connectors --json`), and the owner's switches. Owned by `AppState`, so a
/// write in flight survives closing Settings. Switches are written through
/// the CLI (`watchtower config set`, the single writer of the row's
/// `configKey`); a session reads them when it starts, so a successful write
/// calls `onSwitched` (the chat pool's `retireIdleSessions`) and the next
/// turn starts a session with the new set. Embedded chats never get these
/// tools (v1, decision Q2).
@MainActor
@Observable
package final class AssistantConnectorsModel {
    /// The last list read; nil when there is none yet or it could not be read.
    package private(set) var file: AssistantConnectorsList?
    package private(set) var switches: AssistantConnectorSwitches
    /// Whether `switches` holds the saved values: false until config.yaml
    /// was read once. Until then nothing shows on and the switches are
    /// locked, so a config that turned the connectors off never shows them on.
    package private(set) var switchesKnown = false
    package private(set) var isWriting = false
    /// Why the list or the switches could not be read; reset by each read.
    package private(set) var readError: String?
    /// Why the last switch was not saved; kept until a switch is saved, so
    /// it is still there when Settings is opened again.
    package private(set) var writeError: String?

    /// Called after a switch was written.
    @ObservationIgnored package var onSwitched: (() -> Void)?

    /// `config set` is quick; a CLI that hangs becomes a shown error.
    package static let writeTimeout: TimeInterval = 30
    /// `chat connectors` reads one small file.
    package static let readTimeout: TimeInterval = 10

    @ObservationIgnored private let copySource: () -> AssistantConnectorsCopy?
    @ObservationIgnored private let dbPath: () -> String?
    @ObservationIgnored private let configPath: String
    /// Finds the CLI; called off the main actor, as is the run.
    @ObservationIgnored private let makeRunner: @Sendable () -> (any CLIRunnerProtocol)?
    /// Reads and parses config.yaml; called off the main actor.
    @ObservationIgnored private let readSwitches: @Sendable (String, AssistantConnectorsCopy) throws -> AssistantConnectorSwitches
    /// Writes run one after another, each from the state the previous one left.
    @ObservationIgnored private var lastWrite: Task<Void, Never>?

    /// `copy` and `dbPath` are resolved on every read: the registry can be
    /// replaced and the active workspace (and so the database) can change
    /// while the app runs; a nil `dbPath` leaves the choice to the CLI's own
    /// workspace default.
    package init(
        copy: @escaping () -> AssistantConnectorsCopy? = { AssistantConnectorsCopy.current() },
        dbPath: @escaping () -> String?,
        configPath: String = Constants.configPath,
        makeRunner: @escaping @Sendable () -> (any CLIRunnerProtocol)? = { ProcessCLIRunner.makeDefault() },
        readSwitches: @escaping @Sendable (String, AssistantConnectorsCopy) throws -> AssistantConnectorSwitches
            = { try AssistantConnectorSwitches.read(configPath: $0, copy: $1) }
    ) {
        self.copySource = copy
        self.switches = AssistantConnectorSwitches(serverPrefix: copy()?.serverPrefix ?? "")
        self.dbPath = dbPath
        self.configPath = configPath
        self.makeRunner = makeRunner
        self.readSwitches = readSwitches
    }

    /// The section's text and the switches' keys: the current registry row's
    /// (`AssistantConnectorsCopy.current()`), read each time; nil when no
    /// harness has assistant connectors (no section).
    package var copy: AssistantConnectorsCopy? { copySource() }

    package var servers: [AssistantConnectorsList.Server] { file?.servers ?? [] }

    /// The `watchtower` arguments that print the list.
    package func listArgs() -> [String] {
        ["chat", "connectors", "--json"] + (dbPath().map { ["--db-path", $0] } ?? [])
    }

    /// Whether the master switch is on as saved; false while not known.
    package var connectorsOn: Bool { switchesKnown && switches.connectors }

    /// Whether the owner's own switch for this connector is on as saved;
    /// false while not known.
    package func isEnabled(_ name: String) -> Bool { switchesKnown && !switches.isDisabled(name) }

    /// Whether the next chat turn gets this connector: both switches on.
    package func isActive(_ name: String) -> Bool { connectorsOn && isEnabled(name) }

    /// Re-reads the switches, then the list, under the registry's copy of
    /// now, both off the main actor. The switches don't wait for the CLI, and
    /// a failure of one never holds back the other. A failed read keeps what
    /// was shown and reports it; a cancelled one (the section left the
    /// screen) changes nothing more.
    package func reload() async {
        guard let copy else { return }
        var errors: [String] = []
        do {
            switches = try await Self.read(configPath, copy, readSwitches)
            switchesKnown = true
        } catch {
            errors.append("\(copy.switchesError): \(error.localizedDescription)")
        }
        if Task.isCancelled { return }
        do {
            file = try AssistantConnectorsList.decode(
                await Self.run(listArgs(), timeout: Self.readTimeout, makeRunner: makeRunner))
        } catch is CancellationError {
            return
        } catch {
            errors.append("\(copy.listError): \(error.localizedDescription)")
        }
        let error = errors.isEmpty ? nil : errors.joined(separator: "\n")
        // The section re-reads every few seconds: log a failure once, not per read.
        if let error, error != readError { _ = Self.logged(error) }
        readError = error
    }

    /// `<configKey>.connectors`: every connector on or off at once.
    package func setAllEnabled(_ on: Bool) async {
        await serialized {
            guard let copy = self.copy, var current = await self.currentSwitches(copy),
                  await self.write(key: "\(copy.configKey).connectors", value: on ? "true" : "false") else { return }
            current.connectors = on
            self.switches = current
            self.switchesKnown = true
        }
    }

    /// `<configKey>.disabled_connectors`: one connector on or off. The list
    /// is re-read from disk right before the write, so a name switched off
    /// elsewhere (or no longer listed) is kept, and written sorted.
    package func setEnabled(name: String, _ on: Bool) async {
        await serialized {
            // `config set` splits the value on commas: such a name can't be stored.
            guard !name.contains(",") else {
                self.writeError = "\"\(name)\" has a comma in its name, so it can't be switched here."
                return
            }
            guard let copy = self.copy, var current = await self.currentSwitches(copy) else { return }
            let disabled = current.disabling(name, !on)
            guard await self.write(key: "\(copy.configKey).disabled_connectors",
                                   value: disabled.joined(separator: ",")) else { return }
            current.disabled = disabled
            self.switches = current
            self.switchesKnown = true
        }
    }

    // MARK: - Private

    private func serialized(_ body: @escaping @MainActor () async -> Void) async {
        let previous = lastWrite
        let task = Task { @MainActor in
            await previous?.value
            await body()
        }
        lastWrite = task
        await task.value
    }

    /// The switches on disk now, for a read-modify-write; nil (and the
    /// error shown) when they can't be read.
    private func currentSwitches(_ copy: AssistantConnectorsCopy) async -> AssistantConnectorSwitches? {
        do {
            return try await Self.read(configPath, copy, readSwitches)
        } catch {
            writeError = Self.logged("The switch was not saved: couldn't read config.yaml: \(error.localizedDescription)")
            return nil
        }
    }

    /// One `config set`; on success clears the write error and calls `onSwitched`.
    private func write(key: String, value: String) async -> Bool {
        isWriting = true
        defer { isWriting = false }
        do {
            _ = try await Self.run(["config", "set", key, value], timeout: Self.writeTimeout, makeRunner: makeRunner)
        } catch {
            writeError = Self.logged("Couldn't save the switch: \(error.localizedDescription)")
            return false
        }
        writeError = nil
        onSwitched?()
        return true
    }

    /// Reads (and parses) config.yaml off the main actor.
    nonisolated private static func read(
        _ path: String,
        _ copy: AssistantConnectorsCopy,
        _ readSwitches: @Sendable (String, AssistantConnectorsCopy) throws -> AssistantConnectorSwitches
    ) async throws -> AssistantConnectorSwitches {
        try readSwitches(path, copy)
    }

    /// Finds the CLI and runs `watchtower <args>`, both off the main actor.
    nonisolated private static func run(
        _ args: [String], timeout: TimeInterval, makeRunner: @Sendable () -> (any CLIRunnerProtocol)?
    ) async throws -> Data {
        guard let runner = makeRunner() else { throw CLIRunnerError.binaryNotFound }
        return try await runner.run(args: args, timeout: timeout)
    }

    /// House style: a plain tagged print beside the message the owner sees.
    private static func logged(_ message: String) -> String {
        print("[AssistantConnectors] \(message)")
        return message
    }
}

extension AssistantConnectorsModel {
    /// A row's status. The list is what the last session saw, so a switch
    /// changed since then speaks for the next turn.
    package nonisolated static func statusText(_ status: AssistantConnectorsList.Status, switchedOn: Bool) -> String {
        guard switchedOn else { return "Off" }
        switch status {
        case .connected: return "Connected"
        case .needsAuth: return "Not connected"
        case .failed: return "Failed to connect"
        case .pending: return "Connecting"
        case .disabled: return "On from the next chat turn"
        }
    }

    /// The tools with the hints their connector declares, e.g.
    /// "search (read-only) · send · delete (destructive)".
    package nonisolated static func toolsText(_ tools: [AssistantConnectorsList.Tool]) -> String {
        tools.map { tool in
            let hints = [tool.readOnly ? "read-only" : nil, tool.destructive ? "destructive" : nil]
                .compactMap { $0 }
            return hints.isEmpty ? tool.name : "\(tool.name) (\(hints.joined(separator: ", ")))"
        }
        .joined(separator: " · ")
    }
}
