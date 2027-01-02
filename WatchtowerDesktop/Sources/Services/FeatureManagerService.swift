import Foundation
import WatchtowerCore

// MARK: - Wire types
//
// Field names mirror the Go CLI's JSON contract exactly (`cmd/features.go`'s
// featureJSON/subToggleJSON/disableResultJSON) — `features list --json` and
// `features disable <id> --dry-run --json`.

struct FeatureInfo: Codable, Identifiable, Equatable {
    let id: String
    let title: String
    let description: String
    let tagline: String
    let benefits: [String]
    let icon: String
    let state: String // enabled | disabled | core
    let core: Bool
    let parent: String
    let configKey: String
    let cost: String
    let feedsInto: [String]
    let subToggles: [FeatureSubToggle]

    enum CodingKeys: String, CodingKey {
        case id, title, description, tagline, benefits, icon, state, core, parent
        case configKey = "config_key", cost
        case feedsInto = "feeds_into", subToggles = "sub_toggles"
    }
}

struct FeatureSubToggle: Codable, Equatable {
    let key, title, description: String
    let enabled: Bool
}

struct FeatureDependents: Codable, Equatable {
    let feature: String
    let dependents: [Dependent]

    struct Dependent: Codable, Equatable {
        let id, title: String
    }
}

/// Envelope for `features list --json` (`{"features": [...]}`) — decode-only
/// plumbing, not part of the wire contract Settings consumes directly.
private struct FeaturesListResponse: Decodable {
    let features: [FeatureInfo]
}

// MARK: - FeatureManagerService

/// Desktop-side manager for Watchtower's product-pillar feature toggles,
/// backed entirely by the `watchtower features` CLI (`internal/features/`,
/// `cmd/features.go`) — no direct config/DB access, so its state is always
/// exactly what the CLI would report.
///
/// UI flow: `load()` populates `features`; toggling a row calls `setPending`
/// (staged, not yet applied); `disabledFeatureIDs` folds `pending` over the
/// last-loaded state so the UI reflects staged changes immediately; a
/// cascade-confirmation dialog (fed by `dependents(of:)`) may add an id to
/// `applyWithDependents` before the user confirms; `apply()` replays every
/// staged change through the CLI as one sequential batch, restarts the
/// daemon once, and reloads.
@MainActor
@Observable
final class FeatureManagerService {
    private(set) var features: [FeatureInfo] = []
    /// Staged, not-yet-applied changes: a feature id, or a sub-toggle's full
    /// config key (e.g. "memory.semantic.enabled"), → desired enabled state.
    var pending: [String: Bool] = [:]
    var loadError: String?
    var isApplying = false
    /// Feature ids the cascade-confirmation dialog has approved disabling
    /// together with their currently-enabled dependents. `apply()` passes
    /// `--with-dependents` for exactly these ids, then clears the set.
    var applyWithDependents: Set<String> = []
    /// True for the whole of an `applySelection()` call.
    private var isApplyingSelection = false
    /// How many features the last `applySelection()` actually changed (0
    /// when the selection matched the live state).
    private(set) var lastSelectionChangeCount = 0

    /// Fires with the freshly computed `disabledFeatureIDs` after every
    /// successful `load()` — including the trailing reload inside a fully
    /// successful `apply()`, which calls `load()` as its last step. Wired by
    /// `AppState` to `FeatureVisibilityStore` so sidebar/navigation
    /// visibility stays in sync with the manager; nil by default, so this
    /// type has no knowledge of that store.
    var onDisabledChanged: ((Set<String>) -> Void)?

    private let runner: CLIRunnerProtocol

    init(runner: CLIRunnerProtocol) {
        self.runner = runner
    }

    /// Every feature id currently disabled, folding staged `pending` changes
    /// over the last-loaded state (pending always wins).
    ///
    /// `pending` is keyed by feature id OR by a sub-toggle's full config key
    /// (e.g. "memory.semantic.enabled"), so only keys that name a real
    /// feature are folded here — otherwise staging a sub-toggle off would
    /// put its config key into a set of FEATURE ids, which the sidebar
    /// filter and tuning-section gates then compare against.
    var disabledFeatureIDs: Set<String> {
        let featureIDs = Set(features.map(\.id))
        var ids = Set(features.filter { $0.state == "disabled" }.map(\.id))
        for (id, enabled) in pending where featureIDs.contains(id) {
            if enabled {
                ids.remove(id)
            } else {
                ids.insert(id)
            }
        }
        return ids
    }

    /// The ids that are off as last loaded, without `pending`.
    var savedDisabledFeatureIDs: Set<String> { Set(features.filter { $0.state == "disabled" }.map(\.id)) }

    func load() async {
        loadError = nil
        do {
            features = try await readList()
            onDisabledChanged?(disabledFeatureIDs)
        } catch {
            loadError = error.localizedDescription
        }
    }

    /// The features as the CLI lists them now. Changes nothing here, so a
    /// check in the background never replaces what the screens show.
    func readList() async throws -> [FeatureInfo] {
        let data = try await runner.run(args: ["features", "list", "--json"])
        return try JSONDecoder().decode(FeaturesListResponse.self, from: data).features
    }

    /// Previews the cascade for disabling `id` (`disable --dry-run --json`)
    /// without writing anything — the input for the Desktop cascade dialog.
    /// The method itself never throws, but it returns nil rather than an
    /// empty list when the CLI call fails, so the caller can tell "asked,
    /// and there are none" apart from "could not ask". Folding the two
    /// together would let a transient CLI failure stage a disable as if the
    /// owner had been shown an empty cascade. The failure is also surfaced
    /// through `loadError` for the UI to render.
    func dependents(of id: String) async -> [FeatureDependents.Dependent]? {
        loadError = nil
        do {
            let data = try await runner.run(args: ["features", "disable", id, "--dry-run", "--json"])
            return try JSONDecoder().decode(FeatureDependents.self, from: data).dependents
        } catch {
            loadError = error.localizedDescription
            return nil
        }
    }

    /// Stages a change, or drops the entry when `enabled` is already the
    /// loaded state — so toggling a row off and back on stages nothing rather
    /// than a round trip through the CLI. That round trip is not free:
    /// `features enable <id>` runs the feature's fast-forward hook (FEAT-03)
    /// and resets its watermarks to now, skipping past history synced in the
    /// meantime, for a feature that was never actually off. It would also
    /// restart the daemon for no change at all.
    ///
    /// A key nothing loaded knows about is staged as-is: with no current
    /// state to compare against (`features` still empty before the first
    /// `load()`, say) dropping it would silently lose the owner's choice.
    func setPending(_ id: String, enabled: Bool) {
        if matchesLoadedState(id, enabled: enabled) {
            pending.removeValue(forKey: id)
            return
        }
        pending[id] = enabled
    }

    /// Throws away every staged change, including any cascade consent
    /// collected for them (before onboarding or a feature suggestion stages its own). Clearing
    /// `pending` alone would leave an `applyWithDependents` entry standing for
    /// a disable that is no longer staged, ready to append `--with-dependents`
    /// to some later disable of the same id (FEAT-04 spirit: consent must not
    /// outlive the decision it was given for).
    func discardPending() {
        pending.removeAll()
        applyWithDependents.removeAll()
    }

    /// Whether `enabled` is already the last-loaded state behind a `pending`
    /// key — a top-level feature id, or a sub-toggle's full config key.
    ///
    /// `state` is tri-state (enabled | disabled | core), read exactly the way
    /// `disabledFeatureIDs` reads it: only "disabled" is off, so an always-on
    /// core feature counts as enabled. A key nothing loaded knows about
    /// matches nothing and therefore stays staged.
    private func matchesLoadedState(_ id: String, enabled: Bool) -> Bool {
        if let feature = features.first(where: { $0.id == id }) {
            return (feature.state != "disabled") == enabled
        }
        if let sub = features.flatMap(\.subToggles).first(where: { $0.key == id }) {
            return sub.enabled == enabled
        }
        return false
    }

    /// Replays every staged `pending` change through the CLI, sequentially
    /// and in a deterministic (sorted-key) order. A key that matches a
    /// top-level feature id routes through `features enable`/`disable`;
    /// anything else is treated as a sub-toggle's config key and routes
    /// through `config set <key> <bool>`.
    ///
    /// Each entry is removed from `pending` only once its own CLI call has
    /// actually succeeded — not optimistically up front, and not as one
    /// final bulk clear (the Jira Features screen's per-toggle rollback
    /// precedent, adapted: a "restore the whole batch" rollback would put
    /// an already-applied entry back into `pending`, inviting a redundant
    /// or confusing re-apply). On the first failed call the loop stops:
    /// everything already removed stays removed (it is genuinely live
    /// now), and the failed entry plus anything not yet attempted stays in
    /// `pending` for the user to retry.
    ///
    /// `restart()` fires whenever at least one change actually went live —
    /// even from a batch that then failed partway through: the feature
    /// exists to stop unwanted AI/token spend, so a user who successfully
    /// disabled something expects it to stop now, not only after some
    /// later fully-successful apply. `load()` always runs at the end,
    /// success or failure, so `features`/`disabledFeatureIDs` (and
    /// `onDisabledChanged`) never go stale relative to whatever subset of
    /// the batch actually landed.
    ///
    /// A `restart()` that throws (H11: it never leaves the system without a
    /// daemon, but it can still fail to bring one back) is caught here
    /// rather than left to propagate — the writes it followed already
    /// succeeded, so the toggle itself is not what failed. It still must
    /// not be reported as a quiet success: it takes the same `loadError`
    /// slot as a write failure, unless a write failure already claimed it
    /// (something not persisted outranks a daemon that's merely still
    /// catching up).
    func apply(restart: @MainActor () async throws -> Void) async {
        guard !pending.isEmpty else { return }
        isApplying = true
        defer { isApplying = false }

        let featureIDs = Set(features.map(\.id))
        var appliedCount = 0
        var failure: Error?

        for id in pending.keys.sorted() {
            guard let enabled = pending[id] else { continue }
            do {
                try await applyOne(id: id, enabled: enabled, isFeature: featureIDs.contains(id))
            } catch {
                failure = error
                break
            }
            pending.removeValue(forKey: id)
            appliedCount += 1
        }

        if failure == nil {
            applyWithDependents = []
        }
        if appliedCount > 0 {
            do {
                try await restart()
            } catch {
                if failure == nil { failure = error }
            }
        }

        // Always reload, success or failure: a batch that stopped partway
        // through may still have changed real feature state (the calls
        // that succeeded are live), so skipping this on failure would
        // leave `features` stale and make `disabledFeatureIDs` misreport
        // an already-applied change as unchanged.
        await load()
        if let failure {
            // `load()` just cleared loadError (or set its own reload
            // error) — the apply failure is what the user needs to see
            // and retry, so it takes precedence over a quiet successful
            // reload.
            loadError = failure.localizedDescription
        }
    }

    /// Enables one feature right now, outside the staged batch — the Inbox
    /// Strip's "Enable Reaction Commands" button. Same CLI call as `apply()`
    /// (`features enable <id>`, so the FEAT-03 fast-forward hook runs), same
    /// restart-then-reload tail and the same `isApplying`/`loadError` slots,
    /// but it never replays anything else staged in Settings → Features: a
    /// button on another screen must not apply decisions made (and not yet
    /// saved) there. A staged entry for this same id is superseded by the
    /// enable and dropped once it lands.
    ///
    /// It re-reads the live state first and does nothing unless the feature
    /// is actually disabled: `features enable` always runs its fast-forward
    /// hook, and for `reaction-commands` that hook seeds every reaction not
    /// yet polled as `skipped` — so re-enabling a feature someone already
    /// enabled out of band (the CLI, while this screen held a stale list)
    /// would silently drop the owner's newest reactions as commands.
    func enableNow(_ id: String, restart: @MainActor () async throws -> Void) async {
        await enableNow([id], restart: restart)
    }

    /// `enableNow(_:restart:)` for several features: each one still disabled
    /// is enabled in order (stopping at the first failure), then the daemon
    /// restarts once if anything was enabled. Returns the ids it enabled,
    /// whether the restart ran and succeeded, and whether it did nothing
    /// because another apply was in flight; a failure is in `loadError`.
    @discardableResult
    func enableNow(
        _ ids: [String],
        restart: @MainActor () async throws -> Void
    ) async -> (enabled: [String], restarted: Bool, busy: Bool) {
        let result = await switchNow(ids, on: true, restart: restart)
        return (result.changed, result.restarted, result.busy)
    }

    /// A built-in's **Turn On** when its features are on already: the daemon
    /// stopped it after a run that would not end (AUTO-08). `features enable`
    /// of an enabled feature runs no fast-forward hook (the CLI's
    /// already-enabled guard) and turns such a built-in on again. Returns why
    /// it did not land, nil on success.
    func resumeStoppedBuiltin(_ id: String) async -> String? {
        guard !isApplying else { return nil }
        do {
            _ = try await runner.run(args: ["features", "enable", id])
            return nil
        } catch {
            return error.localizedDescription
        }
    }

    /// `enableNow(_:restart:)`'s mirror — a built-in's **Turn Off** on its
    /// Automations card: each named feature still on is disabled in order
    /// (`features disable <id>`, never `--with-dependents`, so only the named
    /// keys are written — FEAT-04). Same tail and returns as `enableNow`.
    @discardableResult
    func disableNow(
        _ ids: [String],
        restart: @MainActor () async throws -> Void
    ) async -> (disabled: [String], restarted: Bool, busy: Bool) {
        let result = await switchNow(ids, on: false, restart: restart)
        return (result.changed, result.restarted, result.busy)
    }

    /// `enableNow`/`disableNow`'s one body, outside the staged batch: re-reads
    /// the live state first (nothing on a failed read), switches each named
    /// non-core feature not yet in the wanted state in order through
    /// `features enable|disable <id>` (stopping at the first failure; a
    /// staged entry and cascade consent for a switched id are dropped), then
    /// restarts the daemon once if anything switched and reloads. `features
    /// enable` always runs its fast-forward hook (FEAT-03), hence the re-read:
    /// a feature already on is never enabled again.
    private func switchNow(
        _ ids: [String],
        on: Bool,
        restart: @MainActor () async throws -> Void
    ) async -> (changed: [String], restarted: Bool, busy: Bool) {
        guard !isApplying else { return ([], false, true) }
        isApplying = true
        defer { isApplying = false }

        await load()
        guard loadError == nil else { return ([], false, false) }
        let from = on ? "disabled" : "enabled"
        let toSwitch = ids.filter { id in features.first { $0.id == id }?.state == from }
        guard !toSwitch.isEmpty else { return ([], false, false) }

        var failure: Error?
        var changed: [String] = []
        var restarted = false
        for id in toSwitch {
            do {
                _ = try await runner.run(args: ["features", on ? "enable" : "disable", id])
                pending.removeValue(forKey: id)
                applyWithDependents.remove(id)
                changed.append(id)
            } catch {
                failure = error
                break
            }
        }
        if !changed.isEmpty {
            do {
                try await restart()
                restarted = true
            } catch {
                failure = failure ?? error
            }
        }

        await load()
        if let failure {
            loadError = failure.localizedDescription
        }
        return (changed, restarted, false)
    }

    /// Onboarding's write path: makes exactly `enabled` on and the rest of
    /// `managed` off, through the same `features enable`/`disable` calls as
    /// `apply()` but never restarting the daemon — onboarding's completion
    /// step is the only place it starts. Anything staged elsewhere is
    /// discarded first, so only this decision is replayed.
    ///
    /// It re-reads the live state first and does nothing if that fails:
    /// against an empty list `setPending` would stage every id, and
    /// `features enable` on a feature that is already on still runs its
    /// fast-forward hook (FEAT-03). Ids the CLI does not list, or lists as
    /// core, are never staged.
    ///
    /// Returns true when every change landed (the live list was read and
    /// nothing is left pending); false when the read or a write failed —
    /// the reason is in `loadError`, the unwritten remainder in `pending` —
    /// or when another call was still in flight.
    @discardableResult
    func applySelection(enabled: Set<String>, managed: Set<String>) async -> Bool {
        // Covers the whole call, not just apply(): the leading load() is an
        // await too, and a second call landing there would interleave its
        // discardPending()/staging with this one's.
        guard !isApplyingSelection, !isApplying else { return false }
        isApplyingSelection = true
        defer { isApplyingSelection = false }

        lastSelectionChangeCount = 0
        await load()
        guard loadError == nil else { return false }

        discardPending()
        for feature in features where !feature.core && managed.contains(feature.id) {
            setPending(feature.id, enabled: enabled.contains(feature.id))
        }
        let staged = pending.count
        await apply {}
        lastSelectionChangeCount = staged - pending.count
        return loadError == nil && pending.isEmpty
    }

    private func applyOne(id: String, enabled: Bool, isFeature: Bool) async throws {
        guard isFeature else {
            _ = try await runner.run(args: ["config", "set", id, enabled ? "true" : "false"])
            return
        }
        var args = ["features", enabled ? "enable" : "disable", id]
        if !enabled && applyWithDependents.contains(id) {
            args.append("--with-dependents")
        }
        _ = try await runner.run(args: args)
    }
}

// MARK: - Production wiring

extension FeatureManagerService {
    /// Production convenience initializer for `AppState`, resolving the CLI
    /// runner the same way `MeetingRecorderCenter` does (a
    /// resolver defaulting to `ProcessCLIRunner.makeDefault()`) so this type
    /// can still be a plain, always-constructed `let` there instead of an
    /// optional gated on DB/launch timing — `FeatureManagerService` has no DB
    /// dependency at all. Falls back to a runner that reports
    /// `.binaryNotFound` through the normal `loadError` path on first use
    /// for the (dev-only) case where no CLI is resolvable. Tests keep using
    /// `init(runner:)` directly with a fake runner.
    convenience init() {
        self.init(runner: ProcessCLIRunner.makeDefault() ?? UnresolvedCLIRunner())
    }
}

/// Always throws `.binaryNotFound` on `run(args:)` — the fallback the
/// parameterless `FeatureManagerService()` convenience initializer uses only
/// when `ProcessCLIRunner.makeDefault()` itself fails to resolve a binary,
/// and so does `AppState`'s always-constructed `SessionReportCenter`.
struct UnresolvedCLIRunner: CLIRunnerProtocol {
    func run(args: [String]) async throws -> Data {
        throw CLIRunnerError.binaryNotFound
    }

    func runModel(args: [String], origin: CLIOrigin, timeout: TimeInterval?, stdin: Data?) async throws -> Data {
        throw CLIRunnerError.binaryNotFound
    }
}
