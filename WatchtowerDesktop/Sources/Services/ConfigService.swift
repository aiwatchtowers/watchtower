import AppKit
import ChatWire
import Foundation
import Yams
import WatchtowerCore

@MainActor
@Observable
final class ConfigService {
    var activeWorkspace: String?
    var syncInterval: String?
    var syncWorkers: Int?
    var syncThreads: Bool = true
    var initialHistoryDays: Int?
    /// `sync.backfill_days`, read only (readiness's kill-switch check); nil = unset.
    var backfillDays: Int?
    /// Display-only, like `dayPlanEnabled` and `ideasEnabled`: `reload()`
    /// parses it and other views read it, but `save()` never writes
    /// `digest.enabled` back. The Feature Manager CLI (`watchtower features
    /// enable|disable slack-digests`) is the single writer of every feature
    /// on/off key — a second writer here would race it, and because this
    /// property defaults to `false` when the config has no digest section at
    /// all, an ordinary Save on a fresh install used to materialize
    /// `digest.enabled: false`, which is exactly the legacy "all AI off"
    /// signature `config.MigrateFeatureGates` looks for.
    var digestEnabled: Bool = false
    var digestMinMessages: Int?
    var digestLanguage: String?
    private var providerBuckets: [String: [String: Any]] = [:]
    private var editedProviderBuckets: [String: [String: Any]] = [:]
    /// Legacy flat `ai.model`; its edits are tracked as the tier "model".
    var aiModel: String? { didSet { editedModelTiers.insert("model") } }
    /// The model fields edited since the load ("light", "strong", "model"):
    /// a save writes only these, for the provider the form shows.
    @ObservationIgnored private var editedModelTiers: Set<String> = []
    var aiModelLight: String? { didSet { editedModelTiers.insert("light") } }
    var aiModelStrong: String? { didSet { editedModelTiers.insert("strong") } }
    /// `ai.ollama_url` as saved. Read only: `watchtower ai local set` writes it.
    private(set) var aiOllamaURL: String?
    var aiWorkers: Int?
    var briefingHour: Int = 8
    var aiProvider: String?
    var aiFallbackEnabled = false
    var aiFallbackProvider: String?
    @ObservationIgnored private var loadedFallbackEnabled = false
    @ObservationIgnored private var loadedFallbackProvider: String?
    /// `ai.provider` as at the load or the last save (raw: "" stays "").
    @ObservationIgnored private var loadedAIProvider: String?
    /// The model fields as at the load or the last save (raw: nil stays nil).
    @ObservationIgnored private var loadedModels: (model: String?, light: String?, strong: String?)
    let providerConnection: ProviderConnection
    let providerHealth = ProviderSettingsHealth()
    /// Each session agent's executable path by registry id, read as Go's
    /// `config.AgentPath` reads it (`AgentPathConfig`): `agents.<id>.path`,
    /// else the row's legacy key. Absent: auto-detect.
    private(set) var agentPaths: [String: String] = [:]
    /// `agentPaths` as the last load or save left it: save writes only the
    /// ids edited since, so an untouched legacy-only path is not copied.
    @ObservationIgnored private var loadedAgentPaths: [String: String] = [:]
    /// Why an agent's path could not be read (a key present twice in
    /// different cases), by registry id: the field shows it instead of
    /// Auto-detect. Re-read from the file at each load and save.
    private(set) var agentPathErrors: [String: String] = [:]
    /// `workbench.default_agent` (board #399, D1): the agent a new workbench
    /// session, Work on It and a phone start launch unless the owner picks
    /// another. A missing or empty value reads the registry's primary agent;
    /// any other value is kept as written, so an id no row has (or a
    /// wrong-case one) refuses the start, naming the id, and is never read as
    /// another agent. Go twin: `sessionstart.startAgent` and `harness.Resolve`.
    var workbenchDefaultAgent: AgentKind = .primary
    /// `workbenchDefaultAgent` as last read from disk: Save writes the key
    /// only when the owner changed it since (`applyWorkbenchSection`).
    @ObservationIgnored private var loadedWorkbenchDefaultAgent: AgentKind = .primary
    private var defaultAgentEdited: Bool { workbenchDefaultAgent != loadedWorkbenchDefaultAgent }
    var calendarEnabled: Bool = true
    /// Mirrors Go's `DefaultCalendarSyncDaysAhead` (internal/config/defaults.go).
    /// `save()` always writes `calendar.sync_days_ahead`, so a Swift default
    /// that drifts from Go's silently rewrites the daemon's horizon the first
    /// time anything in Settings saves.
    static let defaultCalendarSyncDaysAhead = 7
    var calendarSyncDaysAhead: Int = ConfigService.defaultCalendarSyncDaysAhead
    /// Days of past events kept synced (`calendar.history_days`), the same
    /// knob widening the Go syncers' timeMin. Read-only here — `save()`
    /// preserves whatever is on disk via its merge.
    var calendarHistoryDays: Int = 30
    var gmailEnabled: Bool = true
    var jiraFeatures: [String: Bool] = [:]
    /// Display-only — `save()` never writes `day_plan.enabled`. See
    /// `digestEnabled`.
    var dayPlanEnabled: Bool = true
    var workingHoursStart: String = "09:00"
    var workingHoursEnd: String = "19:00"
    var maxTimeblocks: Int = 3
    var minBacklog: Int = 3
    var maxBacklog: Int = 8
    var transcriptAudioRetentionDays: Int = 30
    /// Display-only — `save()` never writes `ideas.enabled`. See
    /// `digestEnabled`.
    var ideasEnabled: Bool = true
    var ideasMineIntervalHours: Int = 6
    /// `privacy.purge_revoked_data` (board #601): nil = absent, the default
    /// (off) applies. Written only once the owner sets it; the effective
    /// value (policy > this > default) comes from Go,
    /// `watchtower accounts purges --json`.
    var purgeRevokedData: Bool? // swiftlint:disable:this discouraged_optional_boolean
    /// The last `save()` wrote a new purge setting. The daemon reads the
    /// config only at startup, so Settings restarts it after such a Save.
    private(set) var lastSaveChangedPurge = false
    /// `mac_load.enabled`: the daemon measures this Mac's load and the app,
    /// the iPhone and the Stream Deck show it. On unless the file turns it off
    /// by the daemon's weak Bool rules. A service built over a missing or
    /// unparseable file reads on; a reload of a file that stopped parsing keeps
    /// the last value, as the daemon's switch does.
    var macLoadEnabled = true
    /// `mac_load.enabled` as last read from or written to disk. The Usage tab
    /// and the tray line follow it, not an unsaved edit, and `save()` writes
    /// the switch only when it was changed here.
    private(set) var savedMacLoadEnabled = true
    var parseError: String?
    /// `ai.background_runs`, the owner's background AI answer, raw as read
    /// (nil when absent). Read only: its one writer is
    /// `watchtower ai background allow|pause`, and `save()` never writes it.
    private(set) var backgroundRuns: String?
    /// config.yaml exists but could not be read or parsed at the last read of
    /// `backgroundRuns`, so the answer is unknown (reads paused, as in Go).
    private(set) var backgroundRunsUnreadable = false
    /// `ai.provider` as on disk at the last read of the background AI answer
    /// (load, save, `reloadBackgroundRuns`), never the unsaved edit: the
    /// agent Settings → System → AI → Background AI names. An unreadable file keeps
    /// the last one.
    private(set) var savedAIProvider: String?
    /// How many times this instance has saved the file: what a CLI read out of
    /// it before is old then.
    private(set) var saveCount = 0
    let routingApplication: ProviderRoutingApplication

    private let configPath: String
    /// The config write lock, the read inside it and the write
    /// (`ConfigFileAccess.live`; a test records them).
    @ObservationIgnored private let fileAccess: ConfigFileAccess
    /// Raw YAML dictionary — preserved for round-trip editing
    private var rawYAML: [String: Any] = [:]
    /// `calendar.enabled`/`gmail.enabled` as last read from or written to
    /// disk. `save()` writes a switch only when this instance changed it: the
    /// CLI turns a switch on when Google connects (`google add`), and a
    /// Settings window loaded before that must not switch it back off with an
    /// unrelated Save (#740) — nor materialize `false` on a fresh install.
    private var diskCalendarEnabled = true
    private var diskGmailEnabled = true
    /// `privacy.purge_revoked_data` as last read from or written to disk: the
    /// owner's saved setting (the Remove dialogs read it, not an unsaved edit).
    private(set) var diskPurgeRevokedData: Bool? // swiftlint:disable:this discouraged_optional_boolean
    /// The providers' capability rows: the fallback pair is their
    /// `reserve_peer` (LLMTRANSPORT-01), never a Swift copy of the rule.
    @ObservationIgnored private let catalog: AIModelCatalog

    /// The editable fields as the last `reload()` or `save()` left them.
    @ObservationIgnored private var loadedFields: [String: String] = [:]

    convenience init() {
        self.init(configPath: Constants.configPath)
    }

    /// Test-friendly initializer accepting an explicit config file path.
    init(
        configPath: String,
        routingRead: (() async throws -> ChatRoutingStatus)? = nil,
        connection: ProviderConnection? = nil,
        catalog: AIModelCatalog = .shared,
        fileAccess: ConfigFileAccess = .live
    ) {
        self.catalog = catalog
        self.fileAccess = fileAccess
        providerConnection = connection ?? ProviderConnection()
        routingApplication = ProviderRoutingApplication(read: routingRead ?? {
            guard let runner = ProcessCLIRunner.makeDefault() else { throw CLIRunnerError.binaryNotFound }
            let data = try await runner.run(args: ["--config", configPath, "ai", "routing-status"], timeout: 5)
            return try ChatRoutingStatus.parse(data)
        })
        self.configPath = configPath
        reload()
    }

    /// One read of config.yaml, shared by `reload()` and
    /// `reloadBackgroundRuns()` so "unreadable" means the same in both. Only a
    /// confirmed file-not-found is `absent` (a missing file keeps the
    /// defaults); a file that is present but cannot be read, decoded or
    /// parsed — or a path that cannot be checked, such as one in a directory
    /// this process cannot enter — is a third state (#740), as in Go.
    enum ConfigRead {
        case absent
        /// A blank, comments-only or `null` document: an empty config, as the Go CLI reads it.
        case empty
        /// `anyKeyed`: the mappings Go decodes as `map[any]any`
        /// (`GoYAMLText.Read.anyKeyed`).
        case mapping([String: Any], anyKeyed: Set<String>)
        case unreadable(reason: String)
    }

    static func readConfig(atPath path: String) -> ConfigRead {
        readConfigSnapshot(atPath: path).read
    }

    /// `readConfig` with the bytes it parsed (empty for a missing file, nil
    /// when the file cannot be read), so a caller can tell whether two reads
    /// saw the same file.
    static func readConfigSnapshot(atPath path: String) -> (read: ConfigRead, bytes: Data?) {
        do {
            let data = try Data(contentsOf: URL(fileURLWithPath: path))
            return (parseConfig(data), data)
        } catch let error as CocoaError where error.code == .fileReadNoSuchFile {
            return (.absent, Data())
        } catch {
            return (.unreadable(reason: "config.yaml can't be read"), nil)
        }
    }

    private static func parseConfig(_ data: Data) -> ConfigRead {
        guard let str = String(data: data, encoding: .utf8) else {
            return .unreadable(reason: "config.yaml is not UTF-8 text")
        }
        let loaded: GoYAMLText.Read
        do { loaded = try GoYAMLText.read(yaml: str) } catch {
            return .unreadable(reason: error.localizedDescription)
        }
        guard let value = loaded.value, !(value is NSNull) else { return .empty }
        guard let yaml = value as? [String: Any] else {
            return .unreadable(reason: "config.yaml is not a YAML mapping")
        }
        return .mapping(yaml, anyKeyed: loaded.anyKeyed)
    }

    func reload() {
        resetProviderOperations()
        routingApplication.configurationReloaded()
        defer { resetModelEditTracking() }
        let read = Self.readConfig(atPath: configPath)
        adoptBackgroundRuns(read)
        guard case .mapping(let yaml, _) = read else {
            if case .unreadable(let reason) = read { parseError = reason }
            return
        }
        adoptRawConfiguration(yaml)

        if let sync = yaml["sync"] as? [String: Any] {
            syncInterval = sync["poll_interval"] as? String
                ?? (sync["poll_interval"].flatMap { "\($0)" })
            syncWorkers = sync["workers"] as? Int
            syncThreads = (sync["sync_threads"] as? Bool) ?? true
            initialHistoryDays = sync["initial_history_days"] as? Int
            backfillDays = sync["backfill_days"] as? Int
        }

        if let digest = yaml["digest"] as? [String: Any] {
            digestEnabled = (digest["enabled"] as? Bool) ?? false
            digestMinMessages = digest["min_messages"] as? Int
            digestLanguage = digest["language"] as? String
        }

        if let briefing = yaml["briefing"] as? [String: Any] {
            briefingHour = (briefing["hour"] as? Int) ?? 8
        }

        if let ai = try? Self.aiSection(yaml) {
            loadFallback(ai)
            prepareProviderModels(ai)
            loadFlatModels(ai)
            aiWorkers = ai["workers"] as? Int
            aiProvider = ai["provider"] as? String
            aiOllamaURL = ai["ollama_url"] as? String
        }

        loadProviderModels()
        loadCLIPaths(yaml)

        if let calendar = yaml["calendar"] as? [String: Any] {
            calendarEnabled = (calendar["enabled"] as? Bool) ?? true
            diskCalendarEnabled = calendarEnabled
            calendarSyncDaysAhead = (calendar["sync_days_ahead"] as? Int) ?? Self.defaultCalendarSyncDaysAhead
            calendarHistoryDays = (calendar["history_days"] as? Int) ?? 30
        }

        if let gmail = yaml["gmail"] as? [String: Any] {
            gmailEnabled = (gmail["enabled"] as? Bool) ?? true
            diskGmailEnabled = gmailEnabled
        }

        if let jira = yaml["jira"] as? [String: Any],
           let features = jira["features"] as? [String: Bool] {
            jiraFeatures = features
        } else {
            jiraFeatures = [:]
        }

        if let transcripts = yaml["transcripts"] as? [String: Any] {
            transcriptAudioRetentionDays = (transcripts["audio_retention_days"] as? Int) ?? 30
        }

        if let ideas = yaml["ideas"] as? [String: Any] {
            ideasEnabled = (ideas["enabled"] as? Bool) ?? true
            ideasMineIntervalHours = (ideas["mine_interval_hours"] as? Int) ?? 6
        }

        loadDayPlan(yaml)

        purgeRevokedData = (yaml["privacy"] as? [String: Any])?["purge_revoked_data"] as? Bool
        diskPurgeRevokedData = purgeRevokedData
        adoptMacLoad(from: yaml)

        parseError = nil
    }

    private func adoptMacLoad(from yaml: [String: Any]) {
        let raw = (yaml["mac_load"] as? [String: Any])?["enabled"]
        savedMacLoadEnabled = raw.flatMap { try? AssistantConnectorSwitches.weakBool($0, key: "mac_load.enabled") } ?? true
        macLoadEnabled = savedMacLoadEnabled
    }

    private func loadDayPlan(_ yaml: [String: Any]) {
        guard let dayPlan = yaml["day_plan"] as? [String: Any] else { return }
        dayPlanEnabled = (dayPlan["enabled"] as? Bool) ?? true
        workingHoursStart = (dayPlan["working_hours_start"] as? String) ?? "09:00"
        workingHoursEnd = (dayPlan["working_hours_end"] as? String) ?? "19:00"
        maxTimeblocks = (dayPlan["max_timeblocks"] as? Int) ?? 3
        minBacklog = (dayPlan["min_backlog"] as? Int) ?? 3
        maxBacklog = (dayPlan["max_backlog"] as? Int) ?? 8
    }

    /// Re-reads only `ai.background_runs` (plan Decision 12: on activation
    /// and after the Desktop's own allow/pause call). Unsaved Settings edits
    /// stay; `parseError` is left to `reload()`.
    func reloadBackgroundRuns() {
        adoptBackgroundRuns(Self.readConfig(atPath: configPath))
    }

    /// Re-reads only `ai.ollama_url`, after the On This Mac Only section
    /// changed it. Unsaved Settings edits stay.
    func reloadLocalServer() {
        guard case let .mapping(yaml, _) = Self.readConfig(atPath: configPath) else { return }
        aiOllamaURL = (try? Self.aiSection(yaml))?["ollama_url"] as? String
    }

    private func adoptBackgroundRuns(_ read: ConfigRead) {
        switch read {
        case .absent, .empty:
            backgroundRuns = nil
            backgroundRunsUnreadable = false
            savedAIProvider = nil
        case let .mapping(yaml, anyKeyed):
            do {
                backgroundRuns = try Self.backgroundRuns(in: yaml, anyKeyed: anyKeyed)
                backgroundRunsUnreadable = false
                savedAIProvider = try Self.aiSection(yaml)?["provider"] as? String
            } catch {
                backgroundRuns = nil
                backgroundRunsUnreadable = true
            }
        case .unreadable:
            backgroundRuns = nil
            backgroundRunsUnreadable = true
        }
    }

    /// The key of `m` that matches `key` without regard to case, as viper
    /// reads keys; nil when none does. More than one match (`AI` and `Ai`, or
    /// `ai` and `AI`) is ambiguous and throws: Go and the Desktop could pick
    /// different ones, so both fail closed. Twin of Go's `aiconsent.lookupFold`.
    nonisolated static func foldKey(_ m: [String: Any], _ key: String) throws -> String? {
        let matches = m.keys.filter { $0.caseInsensitiveCompare(key) == .orderedSame }
        guard matches.count <= 1 else {
            throw ConfigUnreadableError(reason: "\(key) appears more than once (keys differing only in case)")
        }
        return matches.first
    }

    /// The `ai` section, found as Go finds it; nil when absent or not a mapping.
    static func aiSection(_ yaml: [String: Any]) throws -> [String: Any]? {
        try foldKey(yaml, "ai").flatMap { yaml[$0] as? [String: Any] }
    }

    /// `ai.background_runs` as Go's `aiconsent.parseAnswer` reads it, keys
    /// matched as its `lookupFold` matches them: absent, or a non-string
    /// value, reads as nil; an `ai` mapping holding a key Go reads as no
    /// string (`anyKeyed`) is no `map[string]any` to Go, so it holds no
    /// answer either. `!!binary` bytes that are no text (still `Data`) are
    /// the unknown answer Go reads from them (#2850). Throws when a key is
    /// ambiguous.
    private static func backgroundRuns(in yaml: [String: Any], anyKeyed: Set<String>) throws -> String? {
        guard let aiKey = try foldKey(yaml, "ai"), !anyKeyed.contains(aiKey),
              let ai = yaml[aiKey] as? [String: Any], let key = try foldKey(ai, "background_runs") else { return nil }
        if let data = ai[key] as? Data { return GoYAMLText.binary(data) }
        return ai[key] as? String
    }

    private func adoptRawConfiguration(_ yaml: [String: Any]) {
        rawYAML = yaml
        activeWorkspace = yaml["active_workspace"] as? String
    }

    /// `calendar.enabled` is known to be off. False when config.yaml is
    /// present but unreadable — then the switch is unknown, never "off".
    var calendarSyncReadsOff: Bool {
        parseError == nil && !calendarEnabled
    }

    /// Turns `calendar.enabled` on and saves. Refuses over an unreadable
    /// config.yaml: `save()` would fall back to the last good snapshot and
    /// drop every section it does not own.
    func turnOnCalendarSync() throws {
        if let parseError { throw ConfigUnreadableError(reason: parseError) }
        calendarEnabled = true
        try save()
    }

    private func resetModelEditTracking() {
        editedModelTiers = []
        editedProviderBuckets = [:]
        loadedAIProvider = aiProvider
        loadedModels = (aiModel, aiModelLight, aiModelStrong)
        loadedFields = editableFields
    }

    private func modelTierEdited(_ tier: String) -> Bool {
        editedModelTiers.contains(tier)
    }

    private func prepareProviderModels(_ ai: [String: Any]) {
        providerBuckets = ai["providers"] as? [String: [String: Any]] ?? [:]
        editedProviderBuckets = [:]
    }

    /// The provider an `ai.provider` value names: absent or empty is the
    /// registry's primary provider, as Go reads it (never an
    /// `ai.providers.""` bucket); any other id is kept, an unknown one too.
    private static func providerID(_ raw: String?) -> String {
        AIProvider.fromConfig(raw).rawValue
    }

    /// The flat `ai.model` / `ai.models.<tier>` fields as the file holds
    /// them (nil when absent); a bucket of the shown provider wins after
    /// (`loadProviderModels`).
    private func loadFlatModels(_ ai: [String: Any]) {
        aiModel = ai["model"] as? String
        let models = ai["models"] as? [String: Any]
        aiModelLight = models?["light"] as? String
        aiModelStrong = models?["strong"] as? String
    }

    private func loadProviderModels() {
        if let bucket = providerBuckets[Self.providerID(aiProvider)] {
            let models = bucket["models"] as? [String: Any] ?? [:]
            aiModelLight = models["light"] as? String
            aiModelStrong = models["strong"] as? String
            aiModel = nil
        }
    }

    // Twin of providers.normalizePinnedModel; empty remains provider Default.
    private static func migratedModel(_ model: String?, provider: String) -> String {
        guard let model, !model.isEmpty else { return "" }
        if provider == "claude", model.range(of: "^claude-(opus|sonnet|haiku)-[0-9]", options: .regularExpression) != nil {
            return model.components(separatedBy: "-")[1]
        }
        if provider == "codex", model.range(of: "^gpt-5(\\.[0-5])?(-|$)", options: .regularExpression) != nil { return "" }
        return model
    }

    /// The provider the form shows and routes by: `ai.provider`, an
    /// absent or empty one being the default provider, as Go reads it.
    var effectiveAIProvider: String { Self.providerID(aiProvider) }

    func selectAIProvider(_ provider: String) {
        let old = Self.providerID(aiProvider)
        guard old != provider else { return }
        let legacy = aiModel == "claude-sonnet-4-6" ? nil : aiModel
        let strong = aiModelStrong?.isEmpty == false ? aiModelStrong : legacy
        let currentModels = [
            "light": Self.migratedModel(aiModelLight, provider: old),
            "strong": Self.migratedModel(strong, provider: old)
        ]
        var edits = editedProviderBuckets[old]?["models"] as? [String: Any] ?? [:]
        for tier in editedModelTiers { edits[tier] = currentModels[tier] }
        if !edits.isEmpty { editedProviderBuckets[old] = ["models": edits] }
        var cached = providerBuckets[old] ?? [:]
        cached["models"] = currentModels
        providerBuckets[old] = cached
        providerConnection.invalidate()
        // The fields below are the shown provider's, not edits.
        defer { editedModelTiers = [] }
        // Back to the provider loaded, its tiers unedited: its raw values
        // again (an empty `ai.provider`, a nil tier), so the round trip is
        // no edit.
        if provider == Self.providerID(loadedAIProvider), editedProviderBuckets[provider] == nil {
            aiProvider = loadedAIProvider
            (aiModel, aiModelLight, aiModelStrong) = loadedModels
            return
        }
        // Back to the provider loaded with its tiers edited: still its raw
        // `ai.provider`, so an absent or empty one is not written over.
        aiProvider = provider == Self.providerID(loadedAIProvider) ? loadedAIProvider : provider
        let models = providerBuckets[provider]?["models"] as? [String: Any] ?? [:]
        aiModelLight = models["light"] as? String
        aiModelStrong = models["strong"] as? String
        aiModel = nil
    }

    /// The Settings picker changes the pair together. The lower-level selector
    /// retains validation semantics for callers editing only ai.provider.
    func selectPreferredProvider(_ provider: String) {
        selectAIProvider(provider)
        // Before the catalog is read nothing is known about the pair, and Go
        // refuses to load a file whose enabled fallback is not a pair: the
        // reserve is turned off until the owner picks it again.
        guard catalog.isLoaded else {
            aiFallbackEnabled = false
            if aiFallbackProvider == provider { aiFallbackProvider = nil }
            return
        }
        if let peer = catalog.reservePeer(of: provider) {
            if aiFallbackProvider != nil { aiFallbackProvider = peer }
        } else {
            aiFallbackEnabled = false
            aiFallbackProvider = nil
        }
    }

    /// The reserve the preferred provider pairs with (the catalog's
    /// `reserve_peer`); nil when it pairs with nothing or the catalog is not
    /// read yet — Settings then hides the reserve.
    var reservePeer: String? { catalog.reservePeer(of: Self.providerID(aiProvider)) }

    /// The reserve `ai.fallback.provider` names when it no longer pairs with
    /// the preferred provider under the effective `ai.fallback.peers` list —
    /// the catalog's `reserve_peer` (from `ai models --json`, which follows
    /// that list) is another provider or none. Go reads such a fallback as
    /// off (`FallbackOn`); Settings offers `clearReserve()`. Nil when the
    /// reserve pairs, none is set, or the catalog is not read yet.
    var staleReserve: String? {
        guard catalog.isLoaded, let reserve = aiFallbackProvider, !reserve.isEmpty else { return nil }
        return reservePeer == reserve ? nil : reserve
    }

    /// Drops the reserve (a stale one, most often): the fallback is off and
    /// names no provider once saved.
    func clearReserve() {
        aiFallbackEnabled = false
        aiFallbackProvider = nil
    }

    var connectionConfigPath: String { configPath }
    func refreshProviderHealth() async {
        await providerHealth.refresh {
            guard let runner = ProcessCLIRunner.makeDefault() else { throw CLIRunnerError.binaryNotFound }
            let data = try await runner.run(args: ["--config", configPath, "ai", "routing-status", "--check-again"], timeout: 5)
            return try ChatRoutingStatus.parse(data)
        }
    }

    func reserveModel(_ tier: String) -> String? {
        guard let id = aiFallbackProvider ?? reservePeer else { return nil }
        return (providerBuckets[id]?["models"] as? [String: Any])?[tier] as? String
    }

    func setReserveModel(_ tier: String, value: String?) {
        guard let id = aiFallbackProvider else { return }
        var bucket = providerBuckets[id] ?? [:]
        var models = bucket["models"] as? [String: Any] ?? [:]
        models[tier] = value ?? ""
        bucket["models"] = models
        providerBuckets[id] = bucket
        var edits = editedProviderBuckets[id]?["models"] as? [String: Any] ?? [:]
        edits[tier] = value ?? ""
        editedProviderBuckets[id] = ["models": edits]
        providerConnection.invalidate()
    }

    private func captureLegacyModels(
        _ ai: [String: Any], original: String, selected: String, buckets: inout [String: [String: Any]]
    ) {
        guard original != selected || !editedProviderBuckets.isEmpty,
              buckets[original] == nil else { return }
        let legacy = ai["models"] as? [String: Any] ?? [:]
        let model = ai["model"] as? String
        let fallback = model == "claude-sonnet-4-6" ? nil : model
        let strong = legacy["strong"] as? String
        buckets[original] = ["models": [
            "light": Self.migratedModel(legacy["light"] as? String, provider: original),
            "strong": Self.migratedModel(strong?.isEmpty == false ? strong : fallback, provider: original)
        ]]
    }

    /// The executable path set for the agent `id`; nil: auto-detect.
    func agentPath(_ id: String) -> String? { agentPaths[id] }

    /// Sets (an empty `value` clears) the agent `id`'s executable path; saved
    /// to `agents.<id>.path` by `save()`.
    func setAgentPath(_ id: String, _ value: String?) {
        // Clearing a path that was never set is no edit.
        agentPaths[id] = value?.isEmpty != false && loadedAgentPaths[id] == nil ? nil : value
    }

    /// Why the agent `id`'s path could not be read; nil when it could.
    func agentPathError(_ id: String) -> String? { agentPathErrors[id] }

    /// The path field Settings → Workbench shows for the default agent: only
    /// one the AI settings do not show already, which is the preferred
    /// provider's and its reserve's (`effectiveAIProvider`, `reservePeer`).
    var workbenchPathField: AgentChoicePresentation.PathField? {
        guard let field = AgentChoicePresentation.workbenchPathField(workbenchDefaultAgent),
              field.id != effectiveAIProvider, field.id != reservePeer else { return nil }
        return field
    }

    private func loadCLIPaths(_ yaml: [String: Any]) {
        let (paths, errors) = Self.agentPaths(in: yaml)
        agentPaths = paths
        loadedAgentPaths = paths
        agentPathErrors = errors
        workbenchDefaultAgent = Self.agent(fromYAML: yaml)
        loadedWorkbenchDefaultAgent = workbenchDefaultAgent
    }

    /// Each registry agent's path in `yaml`, and why one of its keys could
    /// not be read: an unreadable path is an error, never an absent one
    /// (Auto-detect). A shadowed key that is unreadable is an error beside
    /// the winning path, which stays known (#2850).
    private static func agentPaths(in yaml: [String: Any]) -> (paths: [String: String], errors: [String: String]) {
        var paths: [String: String] = [:], errors: [String: String] = [:]
        for row in AgentRegistry.shared.rows where !row.setup.pathKey.isEmpty {
            let (pathKey, legacyKey) = (row.setup.pathKey, row.setup.legacyPathKey)
            paths[row.id] = try? AgentPathConfig.path(id: row.id, pathKey: pathKey, legacyKey: legacyKey, in: yaml)
            errors[row.id] = AgentPathConfig.unreadable(id: row.id, pathKey: pathKey, legacyKey: legacyKey, in: yaml)?
                .localizedDescription
        }
        return (paths, errors)
    }

    private func resetProviderOperations() {
        providerConnection.invalidate()
        providerHealth.invalidate()
        aiFallbackEnabled = false
        aiFallbackProvider = nil
        loadedFallbackEnabled = false
        loadedFallbackProvider = nil
    }

    private func loadFallback(_ ai: [String: Any]) {
        aiFallbackEnabled = (ai["fallback"] as? [String: Any])?["enabled"] as? Bool ?? false
        aiFallbackProvider = (ai["fallback"] as? [String: Any])?["provider"] as? String
        loadedFallbackEnabled = aiFallbackEnabled
        loadedFallbackProvider = aiFallbackProvider
    }

    /// `ai.provider` was edited since the load: a save writes it. Unedited,
    /// the file's value (another writer's, maybe) is kept. The picker going
    /// back to the loaded provider restores its raw value
    /// (`selectAIProvider`), so an empty one stays unwritten.
    private var aiProviderEdited: Bool { aiProvider != loadedAIProvider }

    /// Writes only the fallback fields edited since the load; the others keep
    /// the file's values as re-read under the lock.
    private func applyFallback(to ai: inout [String: Any]) {
        let enabledEdited = aiFallbackEnabled != loadedFallbackEnabled
        let providerEdited = aiFallbackProvider != loadedFallbackProvider
        guard enabledEdited || providerEdited else { return }
        var fallback = ai["fallback"] as? [String: Any] ?? [:]
        if enabledEdited { fallback["enabled"] = aiFallbackEnabled }
        if providerEdited { fallback["provider"] = aiFallbackProvider ?? "" }
        ai["fallback"] = fallback
    }

    /// The pair as staged under the lock (`selected`, `ai.fallback`: edited
    /// fields over the file's) against the catalog's rows, whose
    /// `reserve_peer` follows the effective `ai.fallback.peers` list. Only an
    /// edit to the pair is checked: a save of other settings keeps the file's
    /// pair as it is, a stale or invalid one included (Go reads a stale
    /// reserve as off; `staleReserve` offers to clear it). With no catalog
    /// read yet the pair cannot be confirmed, so an enabled fallback edit is
    /// refused.
    private func validateAISelection(_ selected: String, ai: [String: Any]) throws {
        let fallback = ai["fallback"] as? [String: Any] ?? [:]
        let reserve = fallback["provider"] as? String ?? ""
        let enabled = fallback["enabled"] as? Bool == true
        let pairEdited = aiFallbackEnabled != loadedFallbackEnabled || aiFallbackProvider != loadedFallbackProvider
            || aiProviderEdited
        guard pairEdited else { return }
        guard catalog.isLoaded else {
            if !reserve.isEmpty && reserve == selected {
                throw ConfigUnreadableError(reason: "Reserve must be a different provider")
            }
            if enabled {
                throw ConfigUnreadableError(reason: "Provider details are still loading; turn the reserve on again once they load")
            }
            return
        }
        guard catalog.provider(selected) != nil else {
            throw ConfigUnreadableError(reason: "Unknown AI provider")
        }
        if !reserve.isEmpty && (catalog.reservePeer(of: reserve) == nil || reserve == selected) {
            throw ConfigUnreadableError(reason: "Reserve must be a different provider that has a reserve pair")
        }
        if enabled && (reserve.isEmpty || catalog.reservePeer(of: selected) != reserve) {
            throw ConfigUnreadableError(reason: "Enabled fallback requires the preferred provider's reserve pair")
        }
    }

    /// The AI section to update, under its existing key whatever its case
    /// (`AI:` hand-edited): a second lowercase `ai` map would shadow the
    /// owner's background_runs. A section that is ambiguous or not a mapping
    /// throws, so save() refuses rather than overwrite it.
    private static func aiSectionForWrite(_ yaml: [String: Any]) throws -> (key: String, section: [String: Any]) {
        let key = try foldKey(yaml, "ai") ?? "ai"
        let value = yaml[key]
        if value == nil || value is NSNull { return (key, [:]) }
        guard let section = value as? [String: Any] else {
            throw ConfigUnreadableError(reason: "\(key) is not a mapping")
        }
        return (key, section)
    }

    /// Settings' per-provider model edits over the file's buckets.
    private func mergeEditedBuckets(into buckets: inout [String: [String: Any]]) {
        for (id, edited) in editedProviderBuckets {
            var bucket = buckets[id] ?? [:]
            var models = bucket["models"] as? [String: Any] ?? [:]
            for (tier, value) in edited["models"] as? [String: Any] ?? [:] { models[tier] = value }
            bucket["models"] = models
            buckets[id] = bucket
        }
    }

    /// The model fields edited since the load, by tier, as a save writes them.
    private var editedTierValues: [String: String] {
        var values: [String: String] = [:]
        if modelTierEdited("light") { values["light"] = aiModelLight ?? "" }
        if modelTierEdited("strong") { values["strong"] = aiModelStrong ?? "" }
        return values
    }

    /// `buckets[id]` with `edits` over its models and both tiers present.
    private static func bucket(_ id: String, in buckets: [String: [String: Any]], edits: [String: String] = [:]) -> [String: Any] {
        var bucket = buckets[id] ?? [:]
        var models = bucket["models"] as? [String: Any] ?? [:]
        for (tier, value) in edits { models[tier] = value }
        // A tier the file holds (a numeric model id too) stays as written.
        models["light"] = models["light"] ?? ""
        models["strong"] = models["strong"] ?? ""
        bucket["models"] = models
        return bucket
    }

    private func applyAISection(to yaml: inout [String: Any]) throws {
        let (aiKey, section) = try Self.aiSectionForWrite(yaml)
        var ai = section
        var buckets = ai["providers"] as? [String: [String: Any]] ?? [:]
        let selected = Self.providerID(aiProviderEdited ? aiProvider : ai["provider"] as? String)
        // The provider whose models the form showed: its tier edits are its
        // own, even when another writer switched `ai.provider` since the load.
        let shown = Self.providerID(aiProvider)
        applyFallback(to: &ai)
        try validateAISelection(selected, ai: ai)
        let original = Self.providerID(ai["provider"] as? String)
        captureLegacyModels(ai, original: original, selected: selected, buckets: &buckets)
        mergeEditedBuckets(into: &buckets)
        // Flat `ai.models`/`ai.model` hold the shown provider's values only
        // while it is the provider on disk and has no bucket.
        let flat = buckets[shown] == nil && shown == original && shown == selected
        let tiers = editedTierValues
        if !flat && !tiers.isEmpty {
            buckets[shown] = Self.bucket(shown, in: buckets, edits: tiers)
            ai["providers"] = buckets
        }
        // A bucket is written only for a tier edit or a switch: an unrelated
        // save leaves the file's buckets as they are.
        if !editedProviderBuckets.isEmpty || original != selected {
            buckets[selected] = Self.bucket(selected, in: buckets)
            ai["providers"] = buckets
        }
        if flat {
            applyFlatModels(tiers, to: &ai)
        }
        if let val = aiWorkers { ai["workers"] = val } else { ai.removeValue(forKey: "workers") }
        if aiProviderEdited {
            if let val = aiProvider, !val.isEmpty { ai["provider"] = val } else { ai.removeValue(forKey: "provider") }
        }
        if !ai.isEmpty { yaml[aiKey] = ai } else { yaml.removeValue(forKey: aiKey) }
    }

    /// The edited flat fields (`ai.model`, `ai.models.<tier>`); an empty
    /// value removes its key, an unedited one keeps the file's.
    private func applyFlatModels(_ tiers: [String: String], to ai: inout [String: Any]) {
        if modelTierEdited("model") {
            if let val = aiModel, !val.isEmpty { ai["model"] = val } else { ai.removeValue(forKey: "model") }
        }
        guard !tiers.isEmpty else { return }
        var aiModels = (ai["models"] as? [String: Any]) ?? [:]
        for (tier, value) in tiers {
            if value.isEmpty { aiModels.removeValue(forKey: tier) } else { aiModels[tier] = value }
        }
        if !aiModels.isEmpty { ai["models"] = aiModels } else { ai.removeValue(forKey: "models") }
    }

    /// `workbench.default_agent` straight from the file, off the main actor
    /// (the phone hub's slice reads it while publishing): the primary agent
    /// (Claude Code) when the file is missing or unreadable.
    nonisolated static func readWorkbenchDefaultAgent(configPath: String = Constants.configPath) -> AgentKind {
        guard let data = FileManager.default.contents(atPath: configPath),
              let str = String(data: data, encoding: .utf8),
              let yaml = try? GoYAMLText.load(yaml: str) as? [String: Any] else { return .primary }
        return agent(fromYAML: yaml)
    }

    /// Go reads the value exactly (no trimming, no case folding). Absent,
    /// null or empty is the primary agent (Go's `harness.DefaultID`); an id
    /// no session row has stays that unknown kind, refused where it would
    /// start (spec P1, Go's `harness.ErrUnknown`), never read as another
    /// agent. A value that is no plain string reads through `goString`.
    /// Both keys match in any case, as viper reads them; one present twice
    /// in different cases is ambiguous (Go could read either), an unknown
    /// id, never the primary agent.
    nonisolated private static func agent(fromYAML yaml: [String: Any]) -> AgentKind {
        let raw: String?
        do { raw = try defaultAgentValue(in: yaml).flatMap(goString) } catch {
            return AgentKind(registryID: "workbench.default_agent appears more than once")
        }
        guard let raw, !raw.isEmpty else { return .primary }
        return AgentKind(registryID: raw)
    }

    /// `workbench.default_agent` as Yams read it, keys matched in any case
    /// (`foldKey`); nil when absent. Throws when a key is ambiguous.
    nonisolated private static func defaultAgentValue(in yaml: [String: Any]) throws -> Any? {
        guard let section = try foldKey(yaml, "workbench"), let workbench = yaml[section] as? [String: Any],
              let key = try foldKey(workbench, "default_agent") else { return nil }
        return workbench[key]
    }

    /// A non-string scalar as text, approximating viper's weakly typed
    /// decode (`3` → "3", `true` → "1", `3.5` → "3.5") so the refusal names
    /// roughly the value Go refuses; nil for null. Only an approximation, for
    /// the refusal message: Yams reads YAML 1.1 (`yes`/`on` are booleans,
    /// here "1") where Go's YAML 1.2 decoder reads the string "yes", and
    /// other tags may name the value differently from Go. Any such value is
    /// an id no row has either way, refused, never the primary agent — and
    /// it is never written back (`applyWorkbenchSection`). `!!binary` is
    /// read through `GoYAMLText.load`: the text Go reads from it, or for
    /// bytes no Swift string carries "binary <base64>", an unknown id. One
    /// still `Data` holds base64 Go refuses (Go then reads no config at
    /// all): an unknown id too, never Yams's lenient decode of it.
    nonisolated private static func goString(_ value: Any) -> String? {
        switch value {
        case let s as String: return s
        case is NSNull: return nil
        case let b as Bool where type(of: value) == Bool.self: return b ? "1" : "0"
        case let i as Int: return String(i)
        case let d as Double:
            return d == d.rounded() && abs(d) < 1e15 ? String(Int64(d)) : String(d)
        case is Data: return "binary (invalid base64)"
        default: return String(describing: value)
        }
    }

    /// `workbench.default_agent`, written only when the owner edited it here
    /// since the load (`defaultAgentEdited`). Its writers are this Save, Go's
    /// `watchtower config set workbench.default_agent` and onboarding (which
    /// runs that command); the last writer wins only for an edited value: an
    /// unedited one keeps the value Yams parsed from the file Save re-reads
    /// under the lock, never the model's `goString` text of it. Yams then
    /// re-serialises that value like every other scalar of the file (`yes`
    /// is written `true`): pre-existing ConfigService behaviour, not this
    /// key's; a `!!binary` value is the text `GoYAMLText.load` read from it.
    /// Claude Code, the default, is written
    /// only over a value already on disk, so a fresh config gains no section.
    /// An edited value whose agent cannot start yet is refused with its
    /// reason, as `config set` refuses it.
    /// Other `workbench` keys are kept; both keys are matched in any case
    /// (`foldKey`) and keep the case the file spells them in.
    private func applyWorkbenchSection(to yaml: inout [String: Any]) throws {
        guard defaultAgentEdited else { return }
        if let refusal = workbenchDefaultAgent.launchRefusal { throw AgentNotLaunchableError(errorDescription: refusal) }
        let section = try Self.foldKey(yaml, "workbench") ?? "workbench"
        var workbench = (yaml[section] as? [String: Any]) ?? [:]
        let key = try Self.foldKey(workbench, "default_agent")
        if workbenchDefaultAgent == .primary, key == nil { return }
        workbench[key ?? "default_agent"] = workbenchDefaultAgent.rawValue
        yaml[section] = workbench
    }

    /// The default agent picked is one whose sessions cannot be started yet.
    struct AgentNotLaunchableError: LocalizedError {
        let errorDescription: String?
    }

    /// A built-in card's When field was refused: an unknown key or a value
    /// the key cannot hold.
    struct BuiltinParameterError: LocalizedError {
        let key: String
        var errorDescription: String? { "This setting can't be saved here: \(key)" }
    }

    /// A built-in card's When **Save** (`show`'s `builtin.parameters[].key`,
    /// twin: Go `builtin.Param` keys): the only writer of `briefing.hour`,
    /// `day_plan.working_hours_start/end`, `day_plan.max_timeblocks`,
    /// `day_plan.min_backlog/max_backlog` (Morning brief) and
    /// `ideas.mine_interval_hours` (Idea finder).
    /// Re-reads the file and writes just these keys, so nothing else this
    /// instance holds is written. Every value is checked before anything is.
    func saveBuiltinParameters(_ values: [String: String]) throws {
        let yaml = try writeLocked { yaml in
            for (key, value) in values.sorted(by: { $0.key < $1.key }) {
                let (section, field, stored) = try Self.builtinParameter(key: key, value: value)
                var dict = (yaml[section] as? [String: Any]) ?? [:]
                dict[field] = stored
                yaml[section] = dict
            }
            // The backlog's at-least never above its at-most, as the file will hold them.
            let planned = (yaml["day_plan"] as? [String: Any]) ?? [:]
            // Absent keys read as Go's defaults (3 and 8), as `reload()` does.
            if (planned["min_backlog"] as? Int ?? 3) > (planned["max_backlog"] as? Int ?? 8) {
                throw BuiltinParameterError(key: BuiltinAutomationCardModel.minBacklogKey)
            }
        }
        rawYAML = yaml
        if let hour = (yaml["briefing"] as? [String: Any])?["hour"] as? Int { briefingHour = hour }
        let dayPlan = (yaml["day_plan"] as? [String: Any]) ?? [:]
        if let start = dayPlan["working_hours_start"] as? String { workingHoursStart = start }
        if let end = dayPlan["working_hours_end"] as? String { workingHoursEnd = end }
        if let count = dayPlan["max_timeblocks"] as? Int { maxTimeblocks = count }
        if let count = dayPlan["min_backlog"] as? Int { minBacklog = count }
        if let count = dayPlan["max_backlog"] as? Int { maxBacklog = count }
        if let hours = (yaml["ideas"] as? [String: Any])?["mine_interval_hours"] as? Int { ideasMineIntervalHours = hours }
    }

    /// Where a built-in parameter lives in the file and its checked value.
    private static func builtinParameter(key: String, value: String) throws -> (String, String, Any) {
        switch key {
        case "briefing.hour":
            guard let hour = Int(value), (0...23).contains(hour) else { throw BuiltinParameterError(key: key) }
            return ("briefing", "hour", hour)
        case "day_plan.working_hours_start", "day_plan.working_hours_end":
            guard BuiltinAutomationCardModel.isClock(value) else { throw BuiltinParameterError(key: key) }
            return ("day_plan", String(key.dropFirst("day_plan.".count)), value)
        case "day_plan.max_timeblocks", BuiltinAutomationCardModel.minBacklogKey,
             BuiltinAutomationCardModel.maxBacklogKey:
            guard BuiltinAutomationCardModel.isCount(value), let count = Int(value) else {
                throw BuiltinParameterError(key: key)
            }
            return ("day_plan", String(key.dropFirst("day_plan.".count)), count)
        case BuiltinAutomationCardModel.ideasIntervalKey:
            guard BuiltinAutomationCardModel.isInterval(value), let hours = Int(value) else {
                throw BuiltinParameterError(key: key)
            }
            return ("ideas", "mine_interval_hours", hours)
        default:
            throw BuiltinParameterError(key: key)
        }
    }

    /// `yaml` without the background AI answer (`ai.background_runs`, any
    /// key case): config.yaml gone means not answered, as Go reads it
    /// (#1886), so a save from the last reload's snapshot never writes a
    /// cached answer back. An ambiguous section is left whole; the write
    /// then refuses it as it would the file.
    static func withoutBackgroundRuns(_ yaml: [String: Any]) -> [String: Any] {
        guard let aiKey = try? foldKey(yaml, "ai"), var ai = yaml[aiKey] as? [String: Any],
              let key = try? foldKey(ai, "background_runs") else { return yaml }
        var out = yaml
        ai.removeValue(forKey: key)
        out[aiKey] = ai
        return out
    }

    /// `yaml` without On This Mac Only (`ai.local_only`), in every spelling
    /// and key case Go looks for: a snapshot's `enabled: false` would turn off
    /// protection that was turned on since. While the file does not say it,
    /// the daemon goes on holding what it held.
    static func withoutLocalOnly(_ yaml: [String: Any]) -> [String: Any] {
        func drop(_ section: String, from map: [String: Any]) -> [String: Any] {
            map.filter { key, _ in
                let key = key.lowercased()
                return key != section && !key.hasPrefix(section + ".")
            }
        }
        var out = drop("ai.local_only", from: yaml)
        for (key, value) in out where key.lowercased() == "ai" {
            if let ai = value as? [String: Any] { out[key] = drop("local_only", from: ai) }
        }
        return out
    }

    /// Re-reads the file inside the config write lock (`ConfigFileLock`),
    /// lets `change` edit it and writes the whole file through
    /// `ConfigFileWriter` (owner-only: it holds tokens). Returns what was
    /// written. Reading inside the lock, not the `rawYAML` snapshot of the
    /// last reload(), keeps the sections another process wrote meanwhile
    /// (`watchtower jira login`, `ai background allow`, …); `rawYAML` is the
    /// fallback only when the file is gone, without `ai.background_runs` and
    /// `ai.local_only`. A file that exists but cannot be read or parsed throws `ConfigUnreadableError` and is not written: a
    /// snapshot would drop the keys only the file holds.
    private func writeLocked(_ change: (inout [String: Any]) throws -> Void) throws -> [String: Any] {
        var written: [String: Any] = [:]
        try fileAccess.withLock(configPath) { token in
            var yaml = try lockedYAMLOnDisk() ?? Self.withoutLocalOnly(Self.withoutBackgroundRuns(rawYAML))
            try change(&yaml)
            // A `!!binary` Go does not read as text is refused, naming its
            // key (#2850): `load` turned every other one into its text, and
            // an edited value is a string by now. A key twice in different
            // cases is left as it is unless this save edits it (the edit's
            // `foldKey` refuses then).
            if let unwritable = GoYAMLText.unwritableBinary(in: yaml) { throw unwritable }
            try fileAccess.writeConfigFile(try Yams.dump(object: yaml, allowUnicode: true), configPath, token)
            written = yaml
        }
        return written
    }

    func save() throws {
        providerConnection.invalidate()
        providerHealth.invalidate()
        var purgeChanged = false
        let keepDefaultAgent = !defaultAgentEdited
        let yaml = try writeLocked { yaml in
            purgeChanged = try applySettings(to: &yaml)
        }
        saveCount += 1
        // An unedited default agent shows what the file holds now (another
        // writer's value since the load included).
        if keepDefaultAgent { workbenchDefaultAgent = Self.agent(fromYAML: yaml) }
        loadedWorkbenchDefaultAgent = workbenchDefaultAgent
        routingApplication.saved()

        rawYAML = yaml
        // An unedited provider adopts the file's, which save() kept.
        if !aiProviderEdited { aiProvider = (try? Self.aiSection(yaml))?["provider"] as? String }
        loadFallback((try? Self.aiSection(yaml)) ?? [:])
        // What was written fits the allowlist: every key is a string.
        adoptBackgroundRuns(.mapping(yaml, anyKeyed: []))
        lastSaveChangedPurge = purgeChanged
        diskPurgeRevokedData = purgeRevokedData
        adoptMacLoad(from: yaml)
        // The paths and their errors as the file just written holds them: an
        // edit was written, an unedited path another writer changed since the
        // load (`config set`) is what the form shows and the test passes.
        let (paths, pathErrors) = Self.agentPaths(in: yaml)
        agentPaths = paths
        loadedAgentPaths = paths
        agentPathErrors = pathErrors
        // Adopt what is on disk now, so a switch the CLI turned on behind this
        // instance also shows as on.
        adoptGoogleSyncSwitches(from: yaml)
        if let ai = try? Self.aiSection(yaml) {
            providerBuckets = ai["providers"] as? [String: [String: Any]] ?? [:]
            // The flat fields too: the form never shows another provider's tier.
            loadFlatModels(ai)
            loadProviderModels()
        }
        resetModelEditTracking()
    }

    /// Writes this instance's settings into `yaml` (the file as re-read
    /// inside the lock), only the keys Settings owns. Returns whether the
    /// purge setting changed.
    private func applySettings(to yaml: inout [String: Any]) throws -> Bool {
        // `active_workspace` is never written here: the CLI owns it (`auth
        // login`, `config set`) and no Settings control edits it, so the only
        // thing save() could write is the snapshot reload() took — stale after
        // any CLI change, and a nil (service loaded before `auth login` wrote
        // the key) assigned to a dictionary subscript REMOVES the key, which
        // left the daemon unable to start while the Desktop kept working off
        // its first-workspace-dir fallback.

        // Sync section
        var sync = (yaml["sync"] as? [String: Any]) ?? [:]
        if let val = syncInterval, !val.isEmpty { sync["poll_interval"] = val } else { sync.removeValue(forKey: "poll_interval") }
        if let val = syncWorkers { sync["workers"] = val } else { sync.removeValue(forKey: "workers") }
        sync["sync_threads"] = syncThreads
        if let val = initialHistoryDays { sync["initial_history_days"] = val } else { sync.removeValue(forKey: "initial_history_days") }
        if !sync.isEmpty { yaml["sync"] = sync } else { yaml.removeValue(forKey: "sync") }

        // Digest section — `enabled` is deliberately not written, see the
        // `digestEnabled` property.
        var digest = (yaml["digest"] as? [String: Any]) ?? [:]
        if let val = digestMinMessages { digest["min_messages"] = val } else { digest.removeValue(forKey: "min_messages") }
        if let val = digestLanguage, !val.isEmpty { digest["language"] = val } else { digest.removeValue(forKey: "language") }
        if !digest.isEmpty { yaml["digest"] = digest } else { yaml.removeValue(forKey: "digest") }

        // `briefing.hour`, the day plan's keys and `ideas.mine_interval_hours`
        // are not written here: the Morning brief and Idea finder cards
        // (`saveBuiltinParameters`) are their only writer, and a Settings
        // window's snapshot would revert their saves (C2, C3). Nothing else
        // of `ideas` is written: `enabled` is the Feature Manager's (see the
        // `ideasEnabled` property).

        // AI section
        try applyAISection(to: &yaml)

        // Calendar section
        var calendarDict = (yaml["calendar"] as? [String: Any]) ?? [:]
        if calendarEnabled != diskCalendarEnabled { calendarDict["enabled"] = calendarEnabled }
        calendarDict["sync_days_ahead"] = calendarSyncDaysAhead
        yaml["calendar"] = calendarDict

        // Gmail section
        if gmailEnabled != diskGmailEnabled {
            var gmailDict = (yaml["gmail"] as? [String: Any]) ?? [:]
            gmailDict["enabled"] = gmailEnabled
            yaml["gmail"] = gmailDict
        }

        // Transcripts section
        var transcripts = (yaml["transcripts"] as? [String: Any]) ?? [:]
        transcripts["audio_retention_days"] = transcriptAudioRetentionDays
        yaml["transcripts"] = transcripts

        // Executable path overrides: only the ones edited since the load.
        for row in AgentRegistry.shared.rows where !row.setup.pathKey.isEmpty && agentPaths[row.id] != loadedAgentPaths[row.id] {
            yaml = try AgentPathConfig.setting(
                agentPaths[row.id] ?? "", id: row.id, pathKey: row.setup.pathKey, legacyKey: row.setup.legacyPathKey, in: yaml
            )
        }

        try applyWorkbenchSection(to: &yaml)

        if macLoadEnabled != savedMacLoadEnabled {
            var macLoad = (yaml["mac_load"] as? [String: Any]) ?? [:]
            macLoad["enabled"] = macLoadEnabled
            yaml["mac_load"] = macLoad
        }

        // Privacy section: absent stays absent until the owner sets it.
        let purgeChanged = purgeRevokedData != nil && purgeRevokedData != diskPurgeRevokedData
        if let purgeRevokedData {
            var privacy = (yaml["privacy"] as? [String: Any]) ?? [:]
            privacy["purge_revoked_data"] = purgeRevokedData
            yaml["privacy"] = privacy
        }
        return purgeChanged
    }

    /// An edit made here still waits for `save()`.
    var hasUnsavedEdits: Bool {
        !editedModelTiers.isEmpty || !editedProviderBuckets.isEmpty || editableFields != loadedFields
    }

    /// Re-reads config.yaml when nothing awaits `save()`: the one shared copy
    /// (`AppState.sharedConfig`) catches up with a CLI or editor change each
    /// time Settings or the Connections tab shows, and never drops an edit.
    func reloadUnlessEdited() {
        if !hasUnsavedEdits { reload() }
    }

    /// Bookkeeping, not settings: left out of the edit check.
    private static let nonEditableFields: Set<String> = [
        "configPath", "fileAccess", "routingApplication", "_rawYAML", "_parseError", "_lastSaveChangedPurge",
        "_backgroundRuns", "_backgroundRunsUnreadable", "_savedAIProvider", "_saveCount", "_aiOllamaURL",
        "_diskCalendarEnabled", "_diskGmailEnabled", "_diskPurgeRevokedData", "_savedMacLoadEnabled",
        "loadedFields", "loadedAgentPaths", "_agentPathErrors",
        "_providerBuckets", "_editedProviderBuckets", "editedModelTiers",
        "_providerConnection", "_providerHealth", "providerConnection", "providerHealth", "loadedFallbackEnabled", "loadedFallbackProvider",
        "loadedWorkbenchDefaultAgent", "loadedAIProvider", "loadedModels"
    ]

    /// Every settings field (the stored properties, by reflection, so a new
    /// one is covered without a list to keep in step), rendered for comparison.
    private var editableFields: [String: String] {
        var fields: [String: String] = [:]
        for child in Mirror(reflecting: self).children {
            guard let label = child.label, !label.hasPrefix("_$"), !Self.nonEditableFields.contains(label) else { continue }
            fields[label] = Self.comparable(child.value)
        }
        return fields
    }

    /// A field's value as text that is equal exactly when the value is: a
    /// dictionary (`jiraFeatures`) by its sorted keys, since two equal
    /// dictionaries may print their keys in different orders.
    private static func comparable(_ value: Any) -> String {
        guard let dict = value as? [String: Any] else { return String(describing: value) }
        return dict.sorted { $0.key < $1.key }.map { "\($0.key):\(String(describing: $0.value))" }.joined(separator: ",")
    }

    /// A Google sync switch differs from what is on disk: the owner flipped
    /// it here and it awaits `save()`.
    var googleSyncSwitchesChanged: Bool {
        calendarEnabled != diskCalendarEnabled || gmailEnabled != diskGmailEnabled
    }

    /// Re-reads `calendar.enabled`/`gmail.enabled` from disk, leaving every
    /// other field (and any unsaved edit in it) alone, unlike `reload()`: a
    /// Google connect turns them on from the CLI (#740) while Settings shows
    /// them. An unreadable file changes nothing.
    func adoptGoogleSyncSwitchesFromDisk() {
        guard let yaml = currentYAMLOnDisk() else { return }
        adoptGoogleSyncSwitches(from: yaml)
    }

    private func adoptGoogleSyncSwitches(from yaml: [String: Any]) {
        diskCalendarEnabled = ((yaml["calendar"] as? [String: Any])?["enabled"] as? Bool) ?? true
        diskGmailEnabled = ((yaml["gmail"] as? [String: Any])?["enabled"] as? Bool) ?? true
        calendarEnabled = diskCalendarEnabled
        gmailEnabled = diskGmailEnabled
        // What came from disk is no edit: only these two fields join the
        // baseline, so an unsaved edit elsewhere still counts.
        let current = editableFields
        for label in ["_calendarEnabled", "_gmailEnabled"] { loadedFields[label] = current[label] }
    }

    /// Load the current on-disk config as a raw YAML dictionary, without
    /// touching any of the published `@Observable` properties; nil when it
    /// is missing or unreadable. (A write re-reads with `lockedYAMLOnDisk`.)
    private func currentYAMLOnDisk() -> [String: Any]? {
        guard let data = try? fileAccess.read(configPath),
              let str = String(data: data, encoding: .utf8),
              let yaml = try? GoYAMLText.load(yaml: str) as? [String: Any] else {
            return nil
        }
        return yaml
    }

    /// The file as `writeLocked` re-reads it: nil when there is no file; an
    /// unreadable or unparsable file throws.
    private func lockedYAMLOnDisk() throws -> [String: Any]? {
        let data: Data?
        do { data = try fileAccess.read(configPath) } catch {
            throw ConfigUnreadableError(reason: error.localizedDescription)
        }
        guard let data else { return nil }
        guard let str = String(data: data, encoding: .utf8) else {
            throw ConfigUnreadableError(reason: "not UTF-8 text")
        }
        let loaded: Any?
        // A key no write keeps (`! <<`, a `!!binary` key) refuses, naming it.
        do { loaded = try GoYAMLText.load(yaml: str, forWrite: true) } catch let unwritable as GoYAMLText.Unwritable {
            throw unwritable
        } catch {
            throw ConfigUnreadableError(reason: "invalid YAML")
        }
        guard let loaded else { return [:] }
        guard let yaml = loaded as? [String: Any] else {
            throw ConfigUnreadableError(reason: "not a YAML mapping")
        }
        return yaml
    }

    /// Once disk Save succeeds, acknowledge routing even when an independent
    /// feature/privacy operation fails. Keep that operation's error visible.
    func saveAndApply(extraSave: (() async throws -> Void)? = nil) async throws {
        try save()
        var extraError: (any Error)?
        do { try await extraSave?() } catch { extraError = error }
        await applySavedRouting()
        if let extraError { throw extraError }
    }

    func applySavedRouting() async { await routingApplication.applyLatest() }

    func openInEditor() {
        let url = URL(fileURLWithPath: configPath)
        NSWorkspace.shared.open(url)
    }

    func revealInFinder() {
        let url = URL(fileURLWithPath: configPath)
        NSWorkspace.shared.activateFileViewerSelecting([url])
    }
}

/// config.yaml is present but cannot be read or parsed.
struct ConfigUnreadableError: LocalizedError {
    let reason: String
    var errorDescription: String? { "config.yaml can't be read (\(reason)) — fix the file, then try again." }
}
