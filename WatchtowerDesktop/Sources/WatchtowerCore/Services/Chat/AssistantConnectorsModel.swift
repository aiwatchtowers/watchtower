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
    /// The last list read; nil when there is none yet, it could not be read,
    /// or it was read under another copy than today's.
    package var file: AssistantConnectorsList? { readUnderCurrentCopy ? list : nil }
    package private(set) var switches: AssistantConnectorSwitches
    /// Whether `switches` holds the saved values: false until config.yaml
    /// was read once under today's copy (a replaced registry can name
    /// another config key or server prefix). Until then nothing shows on and
    /// the switches are locked, so a config that turned the connectors off
    /// never shows them on.
    package var switchesKnown: Bool { readUnderCurrentCopy && switchesRead }
    package private(set) var isWriting = false
    private var list: AssistantConnectorsList?
    private var switchesRead = false
    /// The copy the shown list and switches were read under.
    private var readUnder: ReadKey?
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
    /// Finds the CLI; called off the main actor, as is the run. Its argument
    /// says whether the runner logs a failure itself (`CLILog`): the list,
    /// re-read every few seconds, is logged here instead, once per error.
    @ObservationIgnored private let makeRunner: @Sendable (_ logsFailures: Bool) -> (any CLIRunnerProtocol)?
    /// Reads and parses config.yaml; called off the main actor.
    @ObservationIgnored private let readSwitches: @Sendable (String, AssistantConnectorsCopy) async throws
        -> AssistantConnectorSwitches
    /// Writes run one after another, each from the state the previous one left.
    @ObservationIgnored private var lastWrite: Task<Void, Never>?
    /// Bumped by every reload start and every switch saved on today's
    /// config key: a reload shows the switches it read only if nothing newer
    /// happened meanwhile.
    @ObservationIgnored private var switchesGeneration = 0
    /// Bumped by every reload start only: a saved switch does not make a
    /// list older, only a newer reload does.
    @ObservationIgnored private var listGeneration = 0
    /// The last read failure logged (with the CLI's exit status); nil after
    /// a read without one.
    @ObservationIgnored private var loggedReadError: String?
    @ObservationIgnored private let log: (String) -> Void

    /// `copy` and `dbPath` are resolved on every read: the registry can be
    /// replaced and the active workspace (and so the database) can change
    /// while the app runs; a nil `dbPath` leaves the choice to the CLI's own
    /// workspace default.
    package init(
        copy: @escaping () -> AssistantConnectorsCopy? = { AssistantConnectorsCopy.current() },
        dbPath: @escaping () -> String?,
        configPath: String = Constants.configPath,
        makeRunner: @escaping @Sendable (_ logsFailures: Bool) -> (any CLIRunnerProtocol)? = {
            defaultRunner(ProcessCLIRunner.makeDefault(), logsFailures: $0)
        },
        readSwitches: @escaping @Sendable (String, AssistantConnectorsCopy) async throws -> AssistantConnectorSwitches
            = { try AssistantConnectorSwitches.read(configPath: $0, copy: $1) },
        log: @escaping (String) -> Void = { print($0) }
    ) {
        self.copySource = copy
        self.switches = AssistantConnectorSwitches(serverPrefix: copy()?.serverPrefix ?? "")
        self.dbPath = dbPath
        self.configPath = configPath
        self.makeRunner = makeRunner
        self.readSwitches = readSwitches
        self.log = log
    }

    /// The production runner: `base` (nil when there is no CLI), quiet when
    /// the model logs the failure itself.
    package nonisolated static func defaultRunner(
        _ base: ProcessCLIRunner?, logsFailures: Bool
    ) -> (any CLIRunnerProtocol)? {
        base.map { logsFailures ? $0 : $0.quiet() }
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
    /// screen) changes nothing more. Switches read before a newer reload
    /// started or a switch was saved are dropped: they may be older. A list
    /// is dropped only by a newer reload, or when the copy it was read under
    /// is no longer today's.
    package func reload() async {
        guard let copy else { return }
        switchesGeneration += 1
        listGeneration += 1
        let switchesStarted = switchesGeneration
        let listStarted = listGeneration
        var errors: [String] = []
        var exitStatus: String?
        do {
            let read = try await Self.read(configPath, copy, readSwitches)
            if Task.isCancelled { return }
            if switchesGeneration == switchesStarted { adopt(read, under: copy) }
        } catch {
            errors.append("\(copy.switchesError): \(error.localizedDescription)")
        }
        if Task.isCancelled { return }
        do {
            let read = try AssistantConnectorsList.decode(
                await Self.run(listArgs(), timeout: Self.readTimeout, logsFailures: false, makeRunner: makeRunner))
            if listGeneration == listStarted, isCurrent(copy) {
                adopt(under: copy)
                list = read
            }
        } catch is CancellationError {
            return
        } catch {
            errors.append("\(copy.listError): \(error.localizedDescription)")
            if case let CLIRunnerError.nonZeroExit(code, _) = error, code != -1 { exitStatus = "exit code \(code)" }
        }
        let error = errors.isEmpty ? nil : errors.joined(separator: "\n")
        let logLine = error.map { error in exitStatus.map { "\(error) (\($0))" } ?? error }
        // The section re-reads every few seconds: log a failure once, not per read.
        if let logLine, logLine != loggedReadError { log("[AssistantConnectors] \(logLine)") }
        loggedReadError = logLine
        readError = error
    }

    /// `<configKey>.connectors`: every connector on or off at once.
    package func setAllEnabled(_ on: Bool) async {
        await serialized {
            guard let copy = self.copy, var current = await self.currentSwitches(copy),
                  await self.write(key: "\(copy.configKey).connectors", value: on ? "true" : "false") else { return }
            current.connectors = on
            self.adoptWritten(current, under: copy)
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
            self.adoptWritten(current, under: copy)
        }
    }

    // MARK: - Private

    /// What ties the switches and the list to a copy.
    private struct ReadKey: Equatable {
        let configKey: String
        let serverPrefix: String
        init(_ copy: AssistantConnectorsCopy) {
            configKey = copy.configKey
            serverPrefix = copy.serverPrefix
        }
    }

    private var readUnderCurrentCopy: Bool { readUnder != nil && readUnder == copy.map(ReadKey.init) }

    private func isCurrent(_ copy: AssistantConnectorsCopy) -> Bool { self.copy.map(ReadKey.init) == ReadKey(copy) }

    /// Notes what is about to be stored was read under `copy`; what was read
    /// under another copy goes.
    private func adopt(under copy: AssistantConnectorsCopy) {
        let key = ReadKey(copy)
        guard key != readUnder else { return }
        readUnder = key
        list = nil
        switchesRead = false
    }

    private func adopt(_ read: AssistantConnectorSwitches, under copy: AssistantConnectorsCopy) {
        adopt(under: copy)
        switches = read
        switchesRead = true
    }

    /// Shows the switches a write saved under `copy` only while `copy` is
    /// still today's. After a replace they belong to the old copy and would
    /// hide what a reload under the new copy showed; the next reload reads
    /// under the new copy instead. A write on today's config key still makes
    /// a reload's switch read older (it may have read before the write
    /// landed); one on another key does not.
    private func adoptWritten(_ written: AssistantConnectorSwitches, under copy: AssistantConnectorsCopy) {
        guard isCurrent(copy) else {
            if self.copy?.configKey == copy.configKey { switchesGeneration += 1 }
            return
        }
        switchesGeneration += 1
        adopt(written, under: copy)
    }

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
            writeError = logged("The switch was not saved: couldn't read config.yaml: \(error.localizedDescription)")
            return nil
        }
    }

    /// One `config set`; on success clears the write error and calls `onSwitched`.
    private func write(key: String, value: String) async -> Bool {
        isWriting = true
        defer { isWriting = false }
        do {
            _ = try await Self.run(
                ["config", "set", key, value], timeout: Self.writeTimeout, logsFailures: true, makeRunner: makeRunner)
        } catch {
            writeError = logged("Couldn't save the switch: \(error.localizedDescription)")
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
        _ readSwitches: @Sendable (String, AssistantConnectorsCopy) async throws -> AssistantConnectorSwitches
    ) async throws -> AssistantConnectorSwitches {
        try await readSwitches(path, copy)
    }

    /// Finds the CLI and runs `watchtower <args>`, both off the main actor.
    nonisolated private static func run(
        _ args: [String],
        timeout: TimeInterval,
        logsFailures: Bool,
        makeRunner: @Sendable (Bool) -> (any CLIRunnerProtocol)?
    ) async throws -> Data {
        guard let runner = makeRunner(logsFailures) else { throw CLIRunnerError.binaryNotFound }
        return try await runner.run(args: args, timeout: timeout)
    }

    /// House style: a plain tagged print beside the message the owner sees.
    private func logged(_ message: String) -> String {
        log("[AssistantConnectors] \(message)")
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
