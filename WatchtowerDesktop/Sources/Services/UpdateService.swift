import Foundation
import AppKit
import CryptoKit
import Security
import WatchtowerCore

/// Handles checking for updates via GitHub Releases API, downloading, and installing.
@MainActor
@Observable
final class UpdateService {
    enum UpdateState: Equatable {
        case idle
        case checking
        case available(version: String, notes: String, downloadURL: URL)
        case downloading(progress: Double)
        case readyToInstall(appPath: URL)
        case installing
        /// The new bundle is in place; the app is quitting to reopen it.
        case restarting
        /// The bundle was replaced but the app did not quit (the quit was
        /// cancelled or is stuck): a manual restart finishes the update.
        case restartRequired
        case error(String)
    }

    /// Which feed this build updates from. Resolved from the build flavor and
    /// the channel keys stamped into Info.plist by build-app.sh. `disabled`
    /// covers dev builds and flavored builds whose profile carried no channel
    /// keys — those must fail closed, never fall back to the public feed.
    enum UpdateChannel: Equatable {
        case publicGitHub
        case gated(feedURL: URL, clientID: String, clientSecret: String)
        case disabled
    }

    var state: UpdateState = .idle

    var isUpdateAvailable: Bool {
        if case .available = state { return true }
        if case .readyToInstall = state { return true }
        return false
    }

    /// The version this app runs as. Instance property so tests can inject one.
    var runningVersion: String = Constants.appVersion

    /// The minimum version the channel requires when this build is older than
    /// it (`min_version`, see "Required updates" below); nil when nothing is
    /// required. Lives with the offer, like `availableVersion`: it survives
    /// the download and install states and a failed check, and only a
    /// successful check replaces or lifts it.
    private(set) var requiredMinVersion: String?

    var isUpdateRequired: Bool { requiredMinVersion != nil }

    /// Where the service writes its diagnostics. Instance property so tests
    /// can record them.
    var log: (String) -> Void = { NSLog("%@", $0) }

    // MARK: - Channel Routing & Helpers

    /// `companyMigrated`: the corp build's company bridge has stored its
    /// company and tied its accounts (`CompanyBridgeLaunch`, #1887 §5) — from
    /// then on the public build serves the install, so the flavored build
    /// takes the public feed. Until then it never does.
    nonisolated static func resolveChannel(
        flavor: String, feedURL: String?, clientID: String?, clientSecret: String?, companyMigrated: Bool
    ) -> UpdateChannel {
        if flavor.isEmpty { return .publicGitHub }
        if flavor == "dev" { return .disabled }
        if companyMigrated { return .publicGitHub }
        guard let feedURL, let url = URL(string: feedURL), url.scheme == "https",
              let clientID, !clientID.isEmpty,
              let clientSecret, !clientSecret.isEmpty else { return .disabled }
        return .gated(feedURL: url, clientID: clientID, clientSecret: clientSecret)
    }

    /// Release assets are produced by build-app.sh as
    /// "Watchtower-<version>-arm64.zip"; match exactly, never "first .zip".
    nonisolated static func expectedPublicAssetName(forTag tag: String) -> String {
        let version = tag.hasPrefix("v") ? String(tag.dropFirst()) : tag
        return "Watchtower-\(version)-arm64.zip"
    }

    /// A manifest for the wrong flavor must never cross over — the zip key
    /// carries the flavor as a "-<flavor>-" token (build-app.sh naming).
    nonisolated static func zipKeyMatchesFlavor(_ zipKey: String, flavor: String) -> Bool {
        zipKey.contains("-\(flavor)-")
    }

    /// Cloudflare Access answers a rejected service token with a redirect to
    /// the login page (or 401/403) — surface that as an auth error so a
    /// revoked token never masquerades as "no updates available".
    nonisolated static func classifyGatedStatus(_ status: Int) -> GatedChannelError? {
        if status == 200 { return nil }
        if (300...399).contains(status) || status == 401 || status == 403 { return .authRejected }
        return .httpError(status)
    }

    nonisolated static func sha256Hex(ofFileAt url: URL) throws -> String {
        let handle = try FileHandle(forReadingFrom: url)
        defer { try? handle.close() }
        var hasher = SHA256()
        while let chunk = try handle.read(upToCount: 1 << 20), !chunk.isEmpty {
            hasher.update(data: chunk)
        }
        return hasher.finalize().map { String(format: "%02x", $0) }.joined()
    }

    private static let repo = "aiwatchtowers/watchtower"

    /// Build flavor stamped into Info.plist by build-app.sh (WTBuildFlavor;
    /// absent on default builds). A flavored build carries a different baked-in
    /// credential set and is distributed out-of-band, so it must never update
    /// from the public release feed — every public release would silently
    /// replace it with the default-credential build (same signer, so the
    /// Team-ID pin would pass). Gated-channel keys route flavored builds to
    /// their own update feed instead of disabling updates outright. The one
    /// exception is a corp install the company bridge has migrated
    /// (`companyMigrated`): its accounts no longer need the baked clients.
    /// Instance property so tests can inject a flavor.
    var buildFlavor: String = CompanyBridgeLaunch.bundleFlavor

    /// Gated-channel keys stamped into Info.plist by build-app.sh (absent on
    /// default and dev builds). Instance properties so tests can inject them.
    var updateFeedURL: String? =
        Bundle.main.object(forInfoDictionaryKey: "WTUpdateFeedURL") as? String
    var updateClientID: String? =
        Bundle.main.object(forInfoDictionaryKey: "WTUpdateClientID") as? String
    var updateClientSecret: String? =
        Bundle.main.object(forInfoDictionaryKey: "WTUpdateClientSecret") as? String

    /// Whether every workspace carries the company bridge's marker; read only
    /// for a flavored build, afresh each time (a stat per workspace), so a
    /// workspace created later gates the feed again. Instance property so
    /// tests can inject it.
    var companyMigrated: () -> Bool = { CompanyBridgeLaunch.workspacesMigrated() }
    /// The company bridge run, over every workspace with a database, right
    /// before a migrated corp build installs a public update (accounts signed
    /// in since the launch's run); false = it failed and the install stops.
    /// Tests replace it.
    var bridgeBeforeInstall: @Sendable () -> Bool = { CompanyBridgeLaunch.runAll() }

    var channel: UpdateChannel {
        let migrated = CompanyBridgeLaunch.applies(flavor: buildFlavor) && companyMigrated()
        return Self.resolveChannel(flavor: buildFlavor, feedURL: updateFeedURL,
                                   clientID: updateClientID, clientSecret: updateClientSecret,
                                   companyMigrated: migrated)
    }

    /// False when this build has no update channel at all (dev, or a flavored
    /// build whose profile carried no channel keys). Settings uses this to
    /// swap the check button for an "out of band" note.
    var updatesSupported: Bool { channel != .disabled }

    /// Set when the current `.available` state came from the gated channel;
    /// carries what the download step needs (headers + expected checksum).
    struct GatedDownloadContext: Equatable {
        let sha256: String
        let clientID: String
        let clientSecret: String
    }
    private var gatedDownload: GatedDownloadContext?

    private static let cacheDir: URL = {
        guard let caches = FileManager.default.urls(for: .cachesDirectory, in: .userDomainMask).first else {
            return FileManager.default.temporaryDirectory.appendingPathComponent("com.watchtower.desktop/updates", isDirectory: true)
        }
        return caches.appendingPathComponent("com.watchtower.desktop/updates", isDirectory: true)
    }()

    // MARK: - Check for Updates

    /// What one check of the channel found, before it touches any state.
    enum CheckResult: Equatable {
        case upToDate
        case found(Offer)
        case failed(String)
    }

    /// A release the channel offers.
    struct Offer: Equatable {
        var version: String
        var notes: String
        var downloadURL: URL
        var gated: GatedDownloadContext?
        /// The channel's raw `min_version`, unvalidated.
        var minVersion: String?
    }

    /// Fetches what the channel offers. Nil = the real network fetch; tests
    /// inject a canned result.
    var fetchCheck: (() async -> CheckResult)?

    /// Check the channel. `background` marks the unattended periodic check:
    /// its failures are logged but leave Settings idle instead of red (a
    /// manual "Check for Updates" still shows the error), and it keeps an
    /// already-found update visible while it runs.
    func checkForUpdates(background: Bool = false) async {
        guard channel != .disabled else {
            state = .idle
            return
        }
        let previous = state
        if case .available = previous, background {
            // Keep offering the known update while the re-check runs.
        } else {
            state = .checking
        }
        let inFlight = state
        let result: CheckResult
        if let fetchCheck {
            result = await fetchCheck()
        } else {
            result = await fetchFromChannel()
        }
        // The user moved on meanwhile (e.g. started the download): a late
        // result must not overwrite that.
        guard state == inFlight else { return }
        await applyCheckResult(result, previous: previous, background: background)
    }

    /// Fold a check result into the state. An update already on offer is only
    /// replaced by a strictly newer one, and never by an error or an
    /// "up to date" — a transient failure must not hide a found update.
    /// The requirement is re-read from every successful check (the channel
    /// may add or drop `min_version` on the same release) and judged against
    /// the release that published it; "up to date" lifts it, a failure
    /// keeps it (and retries a window a busy recorder held back).
    func applyCheckResult(_ result: CheckResult, previous: UpdateState, background: Bool) async {
        switch result {
        case .upToDate:
            requiredMinVersion = nil
            if case .available = previous {
                state = previous
                return
            }
            state = .idle
            availableVersion = nil
            availableNotes = ""
        case .found(let offer):
            if case .available(let known, _, _) = previous, !Self.isNewer(offer.version, than: known) {
                state = previous
                updateRequirement(offer.minVersion, offered: offer.version)
                if background, isUpdateRequired { presentRequired() }
                return
            }
            gatedDownload = offer.gated
            state = .available(version: offer.version, notes: offer.notes, downloadURL: offer.downloadURL)
            updateRequirement(offer.minVersion, offered: offer.version)
            await noteAvailable(version: offer.version, notes: offer.notes, background: background)
        case .failed(let message):
            NSLog("UpdateService: %@ update check failed: %@", background ? "background" : "manual", message)
            if background, isUpdateRequired { presentRequired() }
            if case .available = previous {
                state = previous
                return
            }
            state = background ? .idle : .error(message)
        }
    }

    private func fetchFromChannel() async -> CheckResult {
        switch channel {
        case .disabled:
            return .upToDate
        case .publicGitHub:
            return await fetchPublic()
        case let .gated(feedURL, clientID, clientSecret):
            return await fetchGated(feedURL: feedURL, clientID: clientID, clientSecret: clientSecret)
        }
    }

    private func fetchPublic() async -> CheckResult {
        do {
            let release = try await fetchLatestRelease()
            guard Self.isNewer(release.tagName, than: runningVersion) else { return .upToDate }

            let expected = Self.expectedPublicAssetName(forTag: release.tagName)
            guard let asset = release.assets.first(where: { $0.name == expected }) else {
                return .failed("No asset named \(expected) in release \(release.tagName)")
            }
            guard let url = URL(string: asset.browserDownloadURL) else {
                return .failed("Invalid download URL")
            }
            let body = Self.splitMinVersionMarker(release.body ?? "")
            return .found(Offer(version: release.tagName, notes: body.notes, downloadURL: url, gated: nil,
                                minVersion: body.minVersion))
        } catch {
            return .failed(error.localizedDescription)
        }
    }

    private func fetchGated(feedURL: URL, clientID: String, clientSecret: String) async -> CheckResult {
        do {
            let manifestURL = feedURL.appendingPathComponent("dl/manifest/\(buildFlavor).json")
            let data = try await gatedGET(manifestURL, clientID: clientID, clientSecret: clientSecret)
            guard let manifest = try? JSONDecoder().decode(GatedManifest.self, from: data) else {
                return .failed("Update manifest is malformed")
            }
            guard Self.zipKeyMatchesFlavor(manifest.zipKey, flavor: buildFlavor) else {
                return .failed("Update manifest points at a different build flavor (\(manifest.zipKey))")
            }
            guard Self.isNewer(manifest.version, than: runningVersion) else { return .upToDate }

            let context = GatedDownloadContext(
                sha256: manifest.sha256, clientID: clientID, clientSecret: clientSecret
            )
            let notes = Self.gatedNotesAndMinVersion(manifest)
            return .found(Offer(
                version: manifest.version,
                notes: notes.notes,
                downloadURL: feedURL.appendingPathComponent("dl/\(manifest.zipKey)"),
                gated: context,
                minVersion: notes.minVersion
            ))
        } catch {
            return .failed(error.localizedDescription)
        }
    }

    /// GET on the gated channel. Redirects are never followed — Cloudflare
    /// Access answers a bad/revoked service token with a 302 to its login
    /// page, and following it would hand back HTML that only fails later as
    /// a confusing decode error.
    private func gatedGET(_ url: URL, clientID: String, clientSecret: String) async throws -> Data {
        var request = URLRequest(url: url)
        request.setValue(clientID, forHTTPHeaderField: "CF-Access-Client-Id")
        request.setValue(clientSecret, forHTTPHeaderField: "CF-Access-Client-Secret")
        request.setValue("Watchtower/\(Constants.appVersion)", forHTTPHeaderField: "User-Agent")
        request.timeoutInterval = 15
        let (data, response) = try await URLSession.shared.data(for: request, delegate: RedirectBlocker())
        let status = (response as? HTTPURLResponse)?.statusCode ?? 0
        if let err = Self.classifyGatedStatus(status) { throw err }
        return data
    }

    // MARK: - Periodic Checks

    /// How often a running app re-checks its channel. The app lives in the
    /// tray for weeks (login item), so a launch-only check never announces
    /// anything. 6 h, not hourly: the public channel hits the unauthenticated
    /// GitHub API (60 requests/hour per IP, shared behind an office NAT).
    nonisolated static let checkInterval: Duration = .seconds(6 * 60 * 60)

    private static let lastAnnouncedVersionKey = "lastAnnouncedUpdateVersion"
    private static let lastPresentedVersionKey = "lastPresentedUpdateVersion"

    /// Where the announced-version memo lives. Instance property so tests can
    /// inject an isolated suite.
    var defaults: UserDefaults = .standard

    /// Posts the one "update available" notification for a version and
    /// reports whether it was accepted. Instance property so tests can record
    /// instead of posting.
    var announce: (String) async -> Bool = { await NotificationService.shared.sendUpdateAvailableNotification(version: $0) }

    /// Opens the "update available" window (bringing the app out of the
    /// tray) and reports whether it did. Nil until a scene wires it — a check
    /// that lands before then presents nothing and retries on the next one.
    var presentUpdateWindow: (() -> Bool)?

    /// Version of the update the last check found; nil when none. Survives
    /// `.downloading`/`.readyToInstall`, which carry no version of their own.
    private(set) var availableVersion: String?

    /// Release notes (markdown) of `availableVersion`; empty when the channel
    /// published none. Survives the download/install states like the version.
    private(set) var availableNotes = ""

    /// The periodic-check loop; nil once it has ended. Readable so tests can
    /// await it.
    private(set) var periodicTask: Task<Void, Never>?

    var isPeriodicCheckRunning: Bool { periodicTask != nil }

    /// Check now (every launch — no throttle), then every `checkInterval`
    /// while the app runs. Idempotent. A build without an update channel
    /// starts nothing at all.
    func startPeriodicChecks(
        sleep: @escaping (Duration) async throws -> Void = { try await Task.sleep(for: $0) }
    ) {
        guard updatesSupported, periodicTask == nil else { return }
        periodicTask = Task { [weak self] in
            while !Task.isCancelled {
                // `self?` per call: no strong reference is held across the sleep.
                await self?.runBackgroundCheck()
                do { try await sleep(Self.checkInterval) } catch { break }
            }
            self?.periodicTask = nil
        }
    }

    private func runBackgroundCheck() async {
        // A What's New the last pass could not show (offline, busy recorder,
        // no window yet) is retried here; once seen this is a memo read.
        await showWhatsNewIfUpdated()
        guard Self.shouldAutoCheck(state: state) else {
            // A downloaded update waits for the user; a minimum published
            // meanwhile must still reach them, without touching the download.
            if case .readyToInstall = state {
                await refreshRequirementOnly()
            } else if isUpdateRequired {
                presentRequired()
            }
            return
        }
        await checkForUpdates(background: true)
    }

    /// Re-reads the channel's minimum for the downloaded offer. The download
    /// stays unless a newer release is required that it cannot meet: then
    /// that release replaces it on offer, as a fresh check would. "Up to
    /// date" lifts the requirement; one still standing re-opens the window.
    private func refreshRequirementOnly() async {
        let inFlight = state
        let result: CheckResult = if let fetchCheck { await fetchCheck() } else { await fetchFromChannel() }
        if state == inFlight, result == .upToDate {
            requiredMinVersion = nil
        }
        if state == inFlight, case .found(let offer) = result {
            let downloaded = availableVersion ?? offer.version
            if case .required(let min) = Self.minVersionVerdict(
                Self.parseMinVersion(offer.minVersion), offered: offer.version, running: runningVersion
            ), Self.isNewer(min, than: downloaded) {
                await applyCheckResult(result, previous: .idle, background: true)
                return
            }
            updateRequirement(offer.minVersion, offered: offer.version)
        }
        if isUpdateRequired { presentRequired() }
    }

    /// Whether a background check may run now. Never while a check, download
    /// or install is in flight (the check would overwrite that state). It
    /// does run while an update is on offer, so a newer release replaces a
    /// stale one (`applyCheckResult` keeps the offer on anything else).
    nonisolated static func shouldAutoCheck(state: UpdateState) -> Bool {
        switch state {
        case .idle, .error, .available: true
        case .checking, .downloading, .readyToInstall, .installing, .restarting, .restartRequired: false
        }
    }

    /// One notification per version, ever: the memo outlives relaunches so a
    /// check every launch does not repeat the same push.
    nonisolated static func shouldAnnounce(version: String, lastAnnounced: String?) -> Bool {
        version != lastAnnounced
    }

    /// Record a found update, present its window once per version and
    /// announce it once per version. Each memo is written only when its
    /// surface was actually shown, so a refused push or a window that could
    /// not open yet is retried on the next check instead of being marked as
    /// shown. A manual check only marks the window as seen: the user is
    /// already looking at the update in Settings.
    func noteAvailable(version: String, notes: String = "", background: Bool = true) async {
        availableVersion = version
        availableNotes = notes
        if isUpdateRequired {
            if background { presentRequired() }
        } else {
            presentOncePerVersion(version, background: background)
        }
        let last = defaults.string(forKey: Self.lastAnnouncedVersionKey)
        guard Self.shouldAnnounce(version: version, lastAnnounced: last) else { return }
        guard await announce(version) else { return }
        defaults.set(version, forKey: Self.lastAnnouncedVersionKey)
    }

    /// Never pops a window over a running capture or transcription — that
    /// version is presented by the first check after it ends.
    private func presentOncePerVersion(_ version: String, background: Bool) {
        let last = defaults.string(forKey: Self.lastPresentedVersionKey)
        guard Self.shouldAnnounce(version: version, lastAnnounced: last) else { return }
        if background {
            guard let present = presentUpdateWindow, !isBusy(), present() else { return }
        }
        defaults.set(version, forKey: Self.lastPresentedVersionKey)
    }

    // MARK: - Required updates

    /// A required update opens its window on every background check (and so
    /// at every launch), not once per version — never over a busy recorder.
    private func presentRequired() {
        guard let present = presentUpdateWindow, !isBusy() else { return }
        _ = present()
    }

    /// `min_version` as published: absent, a version, or anything else.
    enum MinVersion: Equatable {
        case absent
        case valid(String)
        case malformed(String)
    }

    /// The one accepted shape: `X`, `X.Y` or `X.Y.Z`, digits only, with an
    /// optional leading `v` (dropped). A suffix such as `-beta` is malformed.
    nonisolated static func parseMinVersion(_ raw: String?) -> MinVersion {
        guard let raw else { return .absent }
        let version = Constants.stripLeadingV(raw.trimmingCharacters(in: .whitespaces))
        let parts = version.split(separator: ".", omittingEmptySubsequences: false)
        let wellFormed = (1...3).contains(parts.count)
            && parts.allSatisfy { $0.allSatisfy { ("0"..."9").contains($0) } && Int($0) != nil }
        return wellFormed ? .valid(version) : .malformed(raw)
    }

    /// The marker a public release carries in its body:
    /// `<!-- min_version: X.Y.Z -->`. GitHub hides HTML comments; the app
    /// strips every marker from the notes it shows and returns the first
    /// one's raw value.
    nonisolated static func splitMinVersionMarker(_ notes: String) -> (notes: String, minVersion: String?) {
        let marker = #"<!--\s*min_version:.*?-->\n?"#
        guard let range = notes.range(of: marker, options: .regularExpression) else { return (notes, nil) }
        let value = notes[range]
            .replacingOccurrences(of: #"^<!--\s*min_version:|-->\n?$"#, with: "", options: .regularExpression)
            .trimmingCharacters(in: .whitespaces)
        return (notes.replacingOccurrences(of: marker, with: "", options: .regularExpression), value)
    }

    /// The gated manifest's notes without the marker, and its minimum. The
    /// corp manifest's notes are the GitHub release body, marker included:
    /// the manifest key wins, the marker is the fallback.
    nonisolated static func gatedNotesAndMinVersion(_ manifest: GatedManifest) -> (notes: String, minVersion: String?) {
        let split = splitMinVersionMarker(manifest.notes ?? "")
        return (split.notes, manifest.minVersion ?? split.minVersion)
    }

    enum MinVersionVerdict: Equatable {
        case notRequired
        case required(String)
        /// A minimum the app cannot honour; logged, and nothing is required.
        case ignored(String)
    }

    /// Required only while the running build is older than the minimum and
    /// the offered release meets it. A malformed minimum, or one no
    /// published release meets, fails open.
    nonisolated static func minVersionVerdict(_ minVersion: MinVersion, offered: String, running: String) -> MinVersionVerdict {
        switch minVersion {
        case .absent:
            return .notRequired
        case .malformed(let raw):
            return .ignored("malformed min_version \"\(raw)\"")
        case .valid(let min):
            guard isNewer(min, than: running) else { return .notRequired }
            guard !isNewer(min, than: offered) else {
                return .ignored("min_version \(min) is newer than the offered \(offered)")
            }
            return .required(min)
        }
    }

    /// Problems already logged this run, so a check every 6 h does not
    /// repeat the same line.
    private var loggedMinVersionProblems: Set<String> = []

    private func updateRequirement(_ raw: String?, offered: String) {
        switch Self.minVersionVerdict(Self.parseMinVersion(raw), offered: offered, running: runningVersion) {
        case .notRequired:
            requiredMinVersion = nil
        case .required(let min):
            requiredMinVersion = min
        case .ignored(let problem):
            requiredMinVersion = nil
            if loggedMinVersionProblems.insert(problem).inserted {
                log("UpdateService: ignoring \(problem)")
            }
        }
    }

    // MARK: - What's New after an update

    struct InstalledRelease: Equatable {
        let version: String
        let notes: String
    }

    /// The release this app was just updated to, shown by the update window
    /// when no newer update is on offer; set by the first launch of a new
    /// version, cleared when that window closes.
    private(set) var installedRelease: InstalledRelease?

    /// This launch's first What's New pass has returned (shown, nothing to
    /// show, or given up until the next pass), or this build has no update
    /// channel. Until then a window may still open, so the background AI
    /// consent sheet waits for it (#1886) instead of stacking under it.
    var isWhatsNewSettled: Bool { !updatesSupported || whatsNewPassReturned }
    private var whatsNewPassReturned = false

    private static let lastLaunchedVersionKey = "lastLaunchedAppVersion"

    /// Release notes of the running version from the channel; nil = could not
    /// fetch (retried next launch), "" = none published. Nil = the real
    /// network fetch; tests inject.
    var fetchInstalledNotes: ((String) async -> String?)?

    nonisolated static func newer(_ a: String?, _ b: String?) -> String? {
        guard let a, let b else { return a ?? b }
        return isNewer(b, than: a) ? b : a
    }

    /// Notes of the gated manifest for the running version: the manifest
    /// holds only the latest release, so once it moved on they are gone ("").
    nonisolated static func gatedNotes(manifestVersion: String, notes: String?, running: String) -> String {
        let same = !isNewer(manifestVersion, than: running) && !isNewer(running, than: manifestVersion)
        return same ? notes ?? "" : ""
    }

    /// Whether this launch is the first of a newer version. Before this memo
    /// existed (`lastLaunched` nil) only an update this app offered counts —
    /// a fresh install shows nothing.
    nonisolated static func shouldShowWhatsNew(current: String, lastLaunched: String?, lastOffered: String?) -> Bool {
        if let lastLaunched { return isNewer(current, than: lastLaunched) }
        guard let lastOffered else { return false }
        return !isNewer(current, than: lastOffered) && !isNewer(lastOffered, than: current)
    }

    /// Once per new version: open the update window on its release notes.
    /// The memo is written only once the window was shown or there is
    /// nothing to show, so an offline launch or a busy recorder retries on
    /// the next launch.
    func showWhatsNewIfUpdated(currentVersion: String = Constants.appVersion) async {
        guard updatesSupported else { return }
        defer { whatsNewPassReturned = true }
        let lastLaunched = defaults.string(forKey: Self.lastLaunchedVersionKey)
        let lastOffered = Self.newer(defaults.string(forKey: Self.lastPresentedVersionKey),
                                     defaults.string(forKey: Self.lastAnnouncedVersionKey))
        // Only forward: a rollback launch must not make the newer build's
        // next launch look like a fresh update.
        let markSeen = {
            guard Self.newer(lastLaunched, currentVersion) == currentVersion else { return }
            self.defaults.set(currentVersion, forKey: Self.lastLaunchedVersionKey)
        }
        guard Self.shouldShowWhatsNew(current: currentVersion, lastLaunched: lastLaunched, lastOffered: lastOffered) else {
            markSeen()
            return
        }
        let fetched = if let fetchInstalledNotes {
            await fetchInstalledNotes(currentVersion)
        } else {
            await fetchNotes(forVersion: currentVersion)
        }
        guard let notes = fetched else { return }
        guard !notes.isEmpty else {
            markSeen()
            return
        }
        guard let present = presentUpdateWindow, !isBusy() else { return }
        installedRelease = InstalledRelease(version: currentVersion, notes: notes)
        guard present() else {
            installedRelease = nil
            return
        }
        markSeen()
    }

    func dismissInstalledRelease() {
        installedRelease = nil
    }

    private func fetchNotes(forVersion version: String) async -> String? {
        do {
            switch channel {
            case .disabled:
                return ""
            case .publicGitHub:
                return try await Self.splitMinVersionMarker(fetchReleaseNotes(tag: "v" + version)).notes
            case let .gated(feedURL, clientID, clientSecret):
                let manifestURL = feedURL.appendingPathComponent("dl/manifest/\(buildFlavor).json")
                let data = try await gatedGET(manifestURL, clientID: clientID, clientSecret: clientSecret)
                let manifest = try JSONDecoder().decode(GatedManifest.self, from: data)
                let notes = manifest.notes.map { Self.splitMinVersionMarker($0).notes }
                return Self.gatedNotes(manifestVersion: manifest.version, notes: notes, running: version)
            }
        } catch {
            NSLog("UpdateService: release notes fetch failed: %@", error.localizedDescription)
            return nil
        }
    }

    // MARK: - Download

    func downloadUpdate() async {
        guard case .available(_, _, let downloadURL) = state else { return }

        state = .downloading(progress: 0)

        do {
            let fm = FileManager.default
            try fm.createDirectory(at: Self.cacheDir, withIntermediateDirectories: true)

            // Clean previous downloads
            let zipPath = Self.cacheDir.appendingPathComponent("update.zip")
            let extractDir = Self.cacheDir.appendingPathComponent("extracted")
            try? fm.removeItem(at: zipPath)
            try? fm.removeItem(at: extractDir)

            // Download with progress
            let (localURL, _) = try await downloadWithProgress(from: downloadURL)

            try fm.moveItem(at: localURL, to: zipPath)

            if let ctx = gatedDownload {
                let actual = try Self.sha256Hex(ofFileAt: zipPath)
                guard actual.caseInsensitiveCompare(ctx.sha256) == .orderedSame else {
                    try? fm.removeItem(at: zipPath)
                    state = .error(GatedChannelError.checksumMismatch.localizedDescription)
                    return
                }
            }

            state = .downloading(progress: 0.9)

            // Extract using ditto (handles macOS resource forks correctly)
            try fm.createDirectory(at: extractDir, withIntermediateDirectories: true)
            let exitCode = try await runProcess(
                path: "/usr/bin/ditto",
                arguments: ["-xk", zipPath.path, extractDir.path]
            )
            guard exitCode == 0 else {
                state = .error("Failed to extract update (exit \(exitCode))")
                return
            }

            // Find the .app inside extracted directory
            guard let appName = try fm.contentsOfDirectory(atPath: extractDir.path)
                .first(where: { $0.hasSuffix(".app") }) else {
                state = .error("No .app found in downloaded archive")
                return
            }

            let appPath = extractDir.appendingPathComponent(appName)
            state = .readyToInstall(appPath: appPath)
        } catch {
            state = .error("Download failed: \(error.localizedDescription)")
        }
    }

    // MARK: - Install

    /// How the install ended, before the relaunch. Split out of `install()` so
    /// the failure mapping is pinned by tests without touching a real bundle.
    enum InstallOutcome: Equatable {
        case installed
        case failed(String)
    }

    /// The side-effecting steps of an install, injectable for tests. `live`
    /// is the only production value. Sendable: they run off the main actor.
    struct InstallSteps: Sendable {
        /// Whether a path can be written to (the app's folder and the app).
        var canWrite: @Sendable (_ url: URL) -> Bool
        /// Move the downloaded app next to the current one (same volume, so
        /// the swap is a rename); returns the staged app's URL.
        var stage: @Sendable (_ newApp: URL, _ currentApp: URL) throws -> URL
        /// Throws when the staged app's signature does not satisfy the code
        /// requirement (`updateRequirement`).
        var verify: @Sendable (_ app: URL, _ requirement: String) throws -> Void
        /// Atomically swap the staged app in for the current one.
        var replace: @Sendable (_ currentApp: URL, _ stagedApp: URL) throws -> Void
        /// Best-effort removal of whatever is left of the staged app.
        var discard: @Sendable (_ stagedApp: URL) -> Void
        /// Re-reads the recorder's busy flag right before the swap: a
        /// capture started during the (slow) verify must still win.
        var isBusy: @Sendable () -> Bool

        static var live: Self {
            Self(
                canWrite: { FileManager.default.isWritableFile(atPath: $0.path) },
                stage: { try UpdateService.stageForReplacement(newApp: $0, currentApp: $1) },
                verify: { try UpdateService.verifySignature(of: $0, requirement: $1) },
                replace: { current, staged in
                    _ = try FileManager.default.replaceItemAt(current, withItemAt: staged, backupItemName: nil, options: [])
                },
                // The staged app sits alone in its item-replacement directory.
                discard: { try? FileManager.default.removeItem(at: $0.deletingLastPathComponent()) },
                isBusy: { UpdateService.recorderIsBusyFromAnyThread() }
            )
        }
    }

    /// Replace the running app's bundle with the downloaded one, entirely
    /// in-process. The old flow handed the swap to a `/bin/sh` script that ran
    /// after Watchtower exited; macOS App Management then saw an unrelated
    /// process modifying an app bundle, blocked it with a TCC prompt, and the
    /// UI sat on "Installing…" forever. Done here, the modifier is Watchtower
    /// itself — signed by the same Team ID as the bundle it replaces — which
    /// App Management allows. Every failure lands in `.error` and leaves the
    /// current app untouched.
    nonisolated static let bridgeFailedMessage =
        "Could not move this build's accounts onto your company before the update — try again in a moment"

    func install() async {
        guard case .readyToInstall(let newAppPath) = state else { return }
        // Same gate as the quit path's "recording in progress" confirmation,
        // but before the swap: once the bundle is replaced, cancelling that
        // dialog can no longer cancel the update, and the still-running old
        // app would spawn the new bundle's CLI.
        guard !isBusy() else {
            // Stay ready: the Settings caption already says what to finish,
            // and the install can be retried as soon as it is done.
            NSLog("UpdateService: install refused: a recording or transcription is busy")
            return
        }
        guard let currentApp = currentAppURL() else {
            NSLog("UpdateService: install refused: not running from an app bundle")
            state = .error("Cannot determine current app location")
            return
        }

        state = .installing
        // A corp build leaving for the public one: the public build has no
        // bridge and no corp clients, so an account signed in since the
        // launch's bridge gets its client record and tie now, or nothing is
        // installed (#1887 T11a). Keyed on where the download came from (a
        // public one carries no gated context), not on the channel now, and
        // every workspace must still carry the marker after the run.
        if CompanyBridgeLaunch.applies(flavor: buildFlavor), gatedDownload == nil {
            let bridged = await ProcessPipes.offPool(bridgeBeforeInstall)
            guard bridged, companyMigrated() else {
                state = .error(Self.bridgeFailedMessage)
                return
            }
        }
        // Staging, the deep signature check (it hashes the whole bundle) and
        // the swap are file-system work: run them off the main actor so the
        // "Installing…" spinner keeps spinning.
        let teamID = teamIdentifier()
        let bundleID = bundleIdentifier()
        let steps = installSteps
        let outcome = await Task.detached(priority: .userInitiated) {
            Self.performInstall(newApp: newAppPath, currentApp: currentApp, teamID: teamID,
                                bundleIdentifier: bundleID, steps: steps)
        }.value
        guard outcome == .installed else {
            if case .failed(let message) = outcome {
                NSLog("UpdateService: install failed: %@", message)
                state = .error(message)
            }
            return
        }
        try? FileManager.default.removeItem(at: Self.cacheDir)
        await relaunch()
    }

    /// Relaunch into the freshly installed bundle: a detached waiter reopens
    /// the app once this process has exited, then the app quits through the
    /// normal quit path. The quit can be refused (the recording-in-progress
    /// confirmation) — past `quitGrace` the bundle is already replaced, so the
    /// UI says so instead of spinning on "Installing…".
    func relaunch() async {
        guard let currentApp = currentAppURL() else {
            NSLog("UpdateService: no app bundle to relaunch; a manual restart finishes the update")
            state = .restartRequired
            return
        }
        do {
            try relaunchSteps.spawn(ProcessInfo.processInfo.processIdentifier, currentApp.path)
        } catch {
            // Never quit without a waiter: the app would close and not come back.
            NSLog("UpdateService: could not start the relaunch waiter: %@", error.localizedDescription)
            state = .restartRequired
            return
        }
        state = .restarting
        relaunchSteps.requestQuit()
        await relaunchSteps.sleep(Self.quitGrace)
        // Still alive: the quit was cancelled or is still stuck.
        NSLog("UpdateService: app did not quit within %ld s of the update; a manual restart finishes it",
              Int(Self.quitGrace.components.seconds))
        state = .restartRequired
    }

    /// The relaunch's side effects, injectable for tests.
    @MainActor
    struct RelaunchSteps {
        /// Start the detached waiter that reopens the app after `pid` exits.
        var spawn: (_ pid: pid_t, _ appPath: String) throws -> Void
        /// Quit through the app's normal quit path, as an update's quit: it
        /// leaves the hosted workbench sessions running (PROJ-20).
        var requestQuit: () -> Void
        /// Wait up to `quitGrace` for the quit to take effect.
        var sleep: (Duration) async -> Void

        static var live: Self {
            Self(
                spawn: { try UpdateService.spawnRelaunchWaiter(pid: $0, appPath: $1) },
                requestQuit: { UpdateService.performOnRunLoop { TrayAppDelegate.requestQuit(forUpdate: true) } },
                sleep: { try? await Task.sleep(for: $0) }
            )
        }
    }

    var relaunchSteps: RelaunchSteps = .live

    /// Runs `action` from the main run loop instead of the current main-queue
    /// job. `relaunch()` runs inside a MainActor task, which is a main-queue
    /// block; calling `NSApp.terminate` there makes `.terminateLater` spin a
    /// nested run loop that never drains the main queue again — the quit
    /// path's own `Task { … reply(true) }` and the `quitGrace` timer both wait
    /// on it, so the app sat on "Restarting…" forever while Cmd+Q (a run-loop
    /// event) still quit fine. A run-loop block is the same context Cmd+Q
    /// runs in.
    nonisolated static func performOnRunLoop(_ action: @escaping @MainActor () -> Void) {
        RunLoop.main.perform {
            MainActor.assumeIsolated { action() }
        }
    }

    /// The running app's bundle; nil outside a `.app` (e.g. `swift test`).
    var currentAppURL: () -> URL? = { UpdateService.currentAppBundleURL() }

    /// The running app's Team ID, read from its own signature.
    var teamIdentifier: () -> String? = { UpdateService.currentTeamIdentifier() }

    /// The running app's bundle identifier; the replacement must carry the
    /// same one (each build flavor matches itself).
    var bundleIdentifier: () -> String? = { Bundle.main.bundleIdentifier }

    nonisolated static let busyMessage =
        "Finish the recording or transcription in progress, then install the update."

    nonisolated static let lateBusyMessage =
        "A recording started while the update was being prepared, so it was not installed. "
        + "Finish the recording, then download the update again."

    /// The recorder's busy flag, readable from the detached install task.
    /// The main actor is only awaiting that task (suspended, not blocked),
    /// so a synchronous hop is safe.
    nonisolated static func recorderIsBusyFromAnyThread() -> Bool {
        if Thread.isMainThread {
            return MainActor.assumeIsolated { AppState.shared.meetingRecorderCenter.isBusy }
        }
        return DispatchQueue.main.sync {
            MainActor.assumeIsolated { AppState.shared.meetingRecorderCenter.isBusy }
        }
    }

    /// True while a meeting capture or transcription job is running. Installs
    /// wait for it. Instance property so tests can inject it.
    var isBusy: () -> Bool = { AppState.shared.meetingRecorderCenter.isBusy }

    /// The install's side-effecting steps; tests inject recorders.
    var installSteps: InstallSteps = .live

    /// How long `relaunch` waits for the app to actually quit before telling
    /// the user to restart by hand. Covers the quit path's own bounded work
    /// (chat sessions, terminals, the 12 s daemon stop, and the deferred
    /// session deletes' 8 s bound, which runs alongside those steps).
    nonisolated static let quitGrace: Duration = .seconds(30)

    /// How long the relaunch waiter keeps waiting for this process to exit
    /// (in 0.2 s ticks). Bounded so a quit the user cancelled does not
    /// reopen the app out of the blue hours later.
    nonisolated static let relaunchWaiterTicks = 600

    /// The install sequence over injectable steps: pin the signer, check the
    /// destination is writable, stage, verify, swap. Nothing destructive
    /// happens before the staged app has passed verification, and a failure
    /// at any step leaves the current bundle as it was.
    ///
    /// The daemon is deliberately not stopped here: it runs from the
    /// `CLIBinaryStore` copy, not from the bundle, and the relaunch's quit
    /// path (then the new app's store sync) stops it. Stopping it here would
    /// leave sync dead for the session whenever the swap then failed, and
    /// would put an `await` between verify and swap, the window in which a
    /// verified staged bundle could be exchanged before this trusted process
    /// moves it into place. Verify and replace run back to back.
    nonisolated static func performInstall(
        newApp: URL,
        currentApp: URL,
        teamID: String?,
        bundleIdentifier: String?,
        steps: InstallSteps
    ) -> InstallOutcome {
        // Pin the replacement's signature to the Team ID of the running app.
        // Without it, verification only proves that *some* signature is valid
        // — an ad-hoc or third-party signed download would pass too. Fail
        // closed: no Team ID (ad-hoc-signed build) → refuse.
        guard let teamID = validTeamIdentifier(teamID) else {
            return .failed("Update aborted: could not determine the running app's Team ID (ad-hoc-signed build). "
                + "Refusing to install an update that can't be verified against a known signer.")
        }
        // ...and to this app's own identity, so another app from the same
        // team can never be installed in its place. Fail closed likewise.
        guard let requirement = updateRequirement(teamID: teamID, bundleIdentifier: bundleIdentifier) else {
            return .failed("Update aborted: could not determine the running app's bundle identifier. "
                + "Refusing to install an update that can't be matched to this app.")
        }

        let folder = currentApp.deletingLastPathComponent()
        // The folder for the swap's rename, and the bundle itself: rename(2)
        // moving a directory also needs write access to it (its "..").
        guard steps.canWrite(folder), steps.canWrite(currentApp) else {
            return .failed("Watchtower can't replace itself in “\(folder.path)” (no write permission). "
                + "Move Watchtower to a folder you can write to, or install the update manually from the DMG.")
        }

        let staged: URL
        do {
            staged = try steps.stage(newApp, currentApp)
        } catch {
            return .failed("Could not prepare the update: \(error.localizedDescription)")
        }

        do {
            try steps.verify(staged, requirement)
        } catch {
            steps.discard(staged)
            return .failed("Update aborted: \(error.localizedDescription)")
        }

        // Synchronous re-check, no await: verify and replace stay adjacent.
        guard !steps.isBusy() else {
            steps.discard(staged)
            return .failed(lateBusyMessage)
        }

        do {
            try steps.replace(currentApp, staged)
        } catch {
            steps.discard(staged)
            return .failed("Could not replace the app: \(error.localizedDescription)")
        }
        steps.discard(staged)
        return .installed
    }

    /// Move the downloaded app into an item-replacement directory on the
    /// current bundle's volume (so `replaceItemAt` is a same-volume swap) and
    /// strip its download quarantine. Returns the staged app's URL.
    nonisolated static func stageForReplacement(newApp: URL, currentApp: URL) throws -> URL {
        let fm = FileManager.default
        let dir = try fm.url(for: .itemReplacementDirectory, in: .userDomainMask,
                             appropriateFor: currentApp, create: true)
        let staged = dir.appendingPathComponent(currentApp.lastPathComponent, isDirectory: true)
        do {
            try fm.moveItem(at: newApp, to: staged)
        } catch {
            try? fm.removeItem(at: dir)
            throw error
        }
        stripQuarantine(at: staged)
        return staged
    }

    /// Recursively remove `com.apple.quarantine` (what the old script's
    /// `xattr -dr` did). Best-effort: a file without the attribute is the
    /// normal case, and a leftover attribute only costs a Gatekeeper check.
    nonisolated static func stripQuarantine(at root: URL) {
        let name = "com.apple.quarantine"
        let remove: (URL) -> Void = { url in
            let failure: Int32? = url.withUnsafeFileSystemRepresentation { path in
                guard let path else { return nil }
                return removexattr(path, name, XATTR_NOFOLLOW) == 0 ? nil : errno
            }
            // ENOATTR (no quarantine on this file) is the normal case.
            if let failure, failure != ENOATTR {
                NSLog("UpdateService: could not clear quarantine on %@: %s", url.path, strerror(failure))
            }
        }
        remove(root)
        guard let walker = FileManager.default.enumerator(at: root, includingPropertiesForKeys: nil) else {
            NSLog("UpdateService: could not walk %@ to clear quarantine", root.path)
            return
        }
        for case let url as URL in walker { remove(url) }
    }

    /// Code-signing checks for the replacement bundle — the in-process
    /// equivalent of `codesign --verify --deep --strict`.
    nonisolated static let signatureValidationFlags = SecCSFlags(
        rawValue: kSecCSCheckAllArchitectures | kSecCSStrictValidate | kSecCSCheckNestedCode
    )

    struct SignatureError: LocalizedError, Equatable {
        let step: String
        let status: OSStatus
        var errorDescription: String? {
            let detail = (SecCopyErrorMessageString(status, nil) as String?) ?? "OSStatus \(status)"
            return "the downloaded app's code signature check failed (\(step): \(detail)) — "
                + "it is damaged or from a different signer. Download the update again, "
                + "or install it manually from the DMG."
        }
    }

    /// Throws unless `app` carries a valid signature satisfying `requirement`
    /// (a code-requirement string, see `updateRequirement`).
    nonisolated static func verifySignature(of app: URL, requirement requirementText: String) throws {
        var requirement: SecRequirement?
        let reqStatus = SecRequirementCreateWithString(requirementText as CFString, [], &requirement)
        guard reqStatus == errSecSuccess, let requirement else {
            throw SignatureError(step: "requirement", status: reqStatus)
        }
        var staticCode: SecStaticCode?
        let codeStatus = SecStaticCodeCreateWithPath(app as CFURL, [], &staticCode)
        guard codeStatus == errSecSuccess, let staticCode else {
            throw SignatureError(step: "read", status: codeStatus)
        }
        let status = SecStaticCodeCheckValidity(staticCode, signatureValidationFlags, requirement)
        guard status == errSecSuccess else { throw SignatureError(step: "validate", status: status) }
    }

    /// Detached waiter that reopens the app once `pid` has exited. It only
    /// runs `open` — it never touches files, so no App Management prompt.
    nonisolated static func spawnRelaunchWaiter(pid: pid_t, appPath: String) throws {
        let process = Process()
        process.executableURL = URL(fileURLWithPath: "/bin/sh")
        process.arguments = relaunchWaiterArguments(pid: pid, appPath: appPath)
        process.standardInput = FileHandle.nullDevice
        process.standardOutput = FileHandle.nullDevice
        process.standardError = FileHandle.nullDevice
        try process.run()
    }

    /// `/bin/sh` arguments for the relaunch waiter: poll for `pid`'s exit (at
    /// most `relaunchWaiterTicks` × 0.2 s), then `open` the app, retrying up
    /// to `relaunchOpenAttempts` times `relaunchOpenRetryDelay` apart. The
    /// retry covers LaunchServices lagging behind the exit: for a moment after
    /// `kill -0` fails it still lists the old process, so `open` sends it a
    /// reopen event instead of launching, gets procNotFound (-600) and exits 1
    /// — the app then never came back. The app has exited by the time anything
    /// goes wrong here, so a timeout or a failed `open` goes to the system log
    /// (`log show --predicate 'process == "logger"'`, tag `watchtower-update`)
    /// instead of /dev/null.
    nonisolated static func relaunchWaiterArguments(pid: pid_t, appPath: String) -> [String] {
        let log = "/usr/bin/logger -t \(relaunchLogTag)"
        let script = "i=0; while kill -0 \(pid) 2>/dev/null; do "
            + "i=$((i+1)); if [ \"$i\" -ge \(relaunchWaiterTicks) ]; then "
            + "\(log) \"relaunch waiter gave up: the app did not quit\"; exit 0; fi; sleep 0.2; done; "
            + "n=0; until /usr/bin/open \"\(shellEscape(appPath))\"; do rc=$?; n=$((n+1)); "
            + "if [ \"$n\" -ge \(relaunchOpenAttempts) ]; then "
            + "\(log) \"relaunch failed: open exited $rc after $n attempts\"; exit 0; fi; "
            + "\(log) \"relaunch: open exited $rc, retrying\"; sleep \(relaunchOpenRetryDelay); done"
        return ["-c", script]
    }

    nonisolated static let relaunchLogTag = "watchtower-update"

    /// How many times the waiter runs `open` before giving up (9 waits, 4.5 s).
    nonisolated static let relaunchOpenAttempts = 10

    /// Seconds between the waiter's `open` attempts, as `sleep` takes them.
    nonisolated static let relaunchOpenRetryDelay = "0.5"

    /// Escape a string for safe use inside double-quoted shell strings.
    /// Only the four characters special inside double quotes need escaping: " \ ` $
    nonisolated static func shellEscape(_ s: String) -> String {
        var result = ""
        for ch in s {
            switch ch {
            case "\"", "\\", "`", "$":
                result.append("\\")
                result.append(ch)
            default:
                result.append(ch)
            }
        }
        return result
    }

    // MARK: - Helpers

    private static func currentAppBundleURL() -> URL? {
        // Bundle.main.bundleURL points to Watchtower.app/
        let bundleURL = Bundle.main.bundleURL
        guard bundleURL.pathExtension == "app" else { return nil }
        return originalURL(ofPossiblyTranslocated: bundleURL)
    }

    /// A quarantined app the Finder never moved runs from a read-only App
    /// Translocation mount (/private/var/folders/…/AppTranslocation/…), where
    /// the swap always fails. Install over (and relaunch from) the bundle the
    /// user actually has instead; the new bundle carries no quarantine, so
    /// that relaunch is no longer translocated. Falls back to `url` when the
    /// original cannot be resolved.
    private static func originalURL(ofPossiblyTranslocated url: URL) -> URL {
        // SecTranslocate.h is public but not in the Security module map, so
        // the two calls are looked up at run time.
        typealias IsTranslocated = @convention(c) (CFURL, UnsafeMutablePointer<Bool>, UnsafeMutableRawPointer?) -> Bool
        typealias OriginalPath = @convention(c) (CFURL, UnsafeMutableRawPointer?) -> Unmanaged<CFURL>?
        guard let security = dlopen("/System/Library/Frameworks/Security.framework/Security", RTLD_LAZY),
              let isSym = dlsym(security, "SecTranslocateIsTranslocatedURL"),
              let originalSym = dlsym(security, "SecTranslocateCreateOriginalPathForURL")
        else { return url }
        let isTranslocated = unsafeBitCast(isSym, to: IsTranslocated.self)
        let originalPath = unsafeBitCast(originalSym, to: OriginalPath.self)
        var translocated = false
        guard isTranslocated(url as CFURL, &translocated, nil), translocated,
              let original = originalPath(url as CFURL, nil)?.takeRetainedValue()
        else { return url }
        return original as URL
    }

    /// A Team ID usable in a designated requirement: exactly 10 alphanumeric
    /// characters (Apple's format). Anything else — nil, empty, "not set",
    /// stray quotes — is rejected, so no unexpected character ever reaches
    /// the requirement string.
    nonisolated static func validTeamIdentifier(_ value: String?) -> String? {
        guard let value, value.range(of: "^[A-Za-z0-9]{10}$", options: .regularExpression) != nil else { return nil }
        return value
    }

    /// Build a code-signing designated-requirement string pinning
    /// verification to a specific Team ID.
    nonisolated static func designatedRequirement(forTeamID teamID: String) -> String {
        "anchor apple generic and certificate leaf[subject.OU] = \"\(teamID)\""
    }

    /// The requirement an update must satisfy: our Team ID AND our own bundle
    /// identifier. Nil (refuse) when the identifier is missing or carries a
    /// character that does not belong in a requirement string.
    nonisolated static func updateRequirement(teamID: String, bundleIdentifier: String?) -> String? {
        guard let bundleIdentifier,
              bundleIdentifier.range(of: "^[A-Za-z0-9.-]+$", options: .regularExpression) != nil else { return nil }
        return designatedRequirement(forTeamID: teamID) + " and identifier \"\(bundleIdentifier)\""
    }

    /// Team ID of the running app, read in-process from its own code
    /// signature. Nil for ad-hoc-signed builds with no Team ID.
    private static func currentTeamIdentifier() -> String? {
        CLIBinaryStore.runningTeamIdentifier()
    }

    /// A GET on the public repository's releases API (`releases/<path>`).
    private func releasesRequest(_ path: String) throws -> URLRequest {
        guard let url = URL(string: "https://api.github.com/repos/\(Self.repo)/releases/\(path)") else {
            throw URLError(.badURL)
        }
        var request = URLRequest(url: url)
        request.setValue("application/vnd.github+json", forHTTPHeaderField: "Accept")
        request.setValue("Watchtower/\(Constants.appVersion)", forHTTPHeaderField: "User-Agent")
        request.timeoutInterval = 15
        return request
    }

    private func fetchLatestRelease() async throws -> GitHubRelease {
        let (data, response) = try await URLSession.shared.data(for: releasesRequest("latest"))
        guard let http = response as? HTTPURLResponse, http.statusCode == 200 else {
            let code = (response as? HTTPURLResponse)?.statusCode ?? 0
            throw UpdateError.httpError(code)
        }

        return try JSONDecoder().decode(GitHubRelease.self, from: data)
    }

    /// The body of the public release `tag`; "" when there is no such release.
    private func fetchReleaseNotes(tag: String) async throws -> String {
        let (data, response) = try await URLSession.shared.data(for: releasesRequest("tags/\(tag)"))
        let status = (response as? HTTPURLResponse)?.statusCode ?? 0
        if status == 404 { return "" }
        guard status == 200 else { throw UpdateError.httpError(status) }
        return try JSONDecoder().decode(GitHubRelease.self, from: data).body ?? ""
    }

    private func downloadWithProgress(from url: URL) async throws -> (URL, URLResponse) {
        var request = URLRequest(url: url)
        request.setValue("Watchtower/\(Constants.appVersion)", forHTTPHeaderField: "User-Agent")
        var delegate: URLSessionTaskDelegate?
        if let ctx = gatedDownload {
            request.setValue(ctx.clientID, forHTTPHeaderField: "CF-Access-Client-Id")
            request.setValue(ctx.clientSecret, forHTTPHeaderField: "CF-Access-Client-Secret")
            delegate = RedirectBlocker()
        }
        let (localURL, response) = try await URLSession.shared.download(for: request, delegate: delegate)
        if gatedDownload != nil {
            let status = (response as? HTTPURLResponse)?.statusCode ?? 0
            if let err = Self.classifyGatedStatus(status) {
                try? FileManager.default.removeItem(at: localURL)
                throw err
            }
        }
        await MainActor.run { state = .downloading(progress: 0.8) }
        return (localURL, response)
    }

    nonisolated private func runProcess(path: String, arguments: [String]) async throws -> Int32 {
        let process = Process()
        process.executableURL = URL(fileURLWithPath: path)
        process.arguments = arguments
        process.standardOutput = FileHandle.nullDevice
        process.standardError = FileHandle.nullDevice
        try process.run()
        return await ProcessPipes.offPool {
            process.waitUntilExit()
            return process.terminationStatus
        }
    }

    /// Compare semantic versions. Returns true if `new` is strictly greater than `current`.
    nonisolated static func isNewer(_ new: String, than current: String) -> Bool {
        let parse: (String) -> [Int] = { version in
            let cleaned = version.hasPrefix("v") ? String(version.dropFirst()) : version
            return cleaned.split(separator: ".").compactMap { Int($0) }
        }
        let newParts = parse(new)
        let currentParts = parse(current)

        for i in 0..<max(newParts.count, currentParts.count) {
            let nv = i < newParts.count ? newParts[i] : 0
            let cv = i < currentParts.count ? currentParts[i] : 0
            if nv > cv { return true }
            if nv < cv { return false }
        }
        return false
    }
}

// MARK: - Models

struct GitHubRelease: Decodable {
    let tagName: String
    let name: String?
    let body: String?
    let assets: [GitHubAsset]

    enum CodingKeys: String, CodingKey {
        case tagName = "tag_name"
        case name, body, assets
    }
}

struct GitHubAsset: Decodable {
    let name: String
    let browserDownloadURL: String
    let size: Int

    enum CodingKeys: String, CodingKey {
        case name
        case browserDownloadURL = "browser_download_url"
        case size
    }
}

enum UpdateError: LocalizedError {
    case httpError(Int)

    var errorDescription: String? {
        switch self {
        case .httpError(let code):
            "GitHub API returned status \(code)"
        }
    }
}

struct GatedManifest: Decodable {
    let version: String
    let zipKey: String
    let sha256: String
    let size: Int?
    let publishedAt: String?
    let notes: String?
    /// The oldest version still allowed to run (`UpdateService.parseMinVersion`).
    /// A value that is not a string reads as malformed instead of breaking
    /// the whole manifest.
    let minVersion: String?

    enum CodingKeys: String, CodingKey {
        case version, sha256, size, notes
        case zipKey = "zip_key"
        case publishedAt = "published_at"
        case minVersion = "min_version"
    }

    init(from decoder: any Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        version = try container.decode(String.self, forKey: .version)
        zipKey = try container.decode(String.self, forKey: .zipKey)
        sha256 = try container.decode(String.self, forKey: .sha256)
        size = try container.decodeIfPresent(Int.self, forKey: .size)
        publishedAt = try container.decodeIfPresent(String.self, forKey: .publishedAt)
        notes = try container.decodeIfPresent(String.self, forKey: .notes)
        if !container.contains(.minVersion) || (try? container.decodeNil(forKey: .minVersion)) == true {
            minVersion = nil
        } else {
            minVersion = (try? container.decode(String.self, forKey: .minVersion)) ?? "<not a string>"
        }
    }
}

enum GatedChannelError: LocalizedError, Equatable {
    case authRejected
    case httpError(Int)
    case checksumMismatch

    var errorDescription: String? {
        switch self {
        case .authRejected:
            "Update channel rejected this build's access credentials — the update token may have been revoked."
        case .httpError(let code):
            "Update channel returned status \(code)"
        case .checksumMismatch:
            "Downloaded update failed checksum verification"
        }
    }
}

// MARK: - Redirect Blocker

/// Refuses HTTP redirects so a Cloudflare Access login bounce surfaces as its
/// 3xx status instead of the login page's HTML.
private final class RedirectBlocker: NSObject, URLSessionTaskDelegate {
    func urlSession(
        _ session: URLSession,
        task: URLSessionTask,
        willPerformHTTPRedirection response: HTTPURLResponse,
        newRequest request: URLRequest
    ) async -> URLRequest? { nil }
}
