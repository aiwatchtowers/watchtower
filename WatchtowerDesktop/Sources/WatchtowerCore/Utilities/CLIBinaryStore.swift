import Foundation
import CryptoKit
import Security
import os

/// Owns the out-of-bundle CLI copy the daemon and all Desktop-spawned CLI
/// processes run from. Rebuilding or updating the app overwrites the bundled
/// CLI, and macOS invalidates the code signature of any live process whose
/// backing file changed — so live processes must never run from the bundle.
///
/// The CLI is a helper bundle, `Watchtower CLI.app` (it embeds the
/// provisioning profile that grants the keychain access group holding the
/// database key, spec §5.3 of the database encryption design). The store
/// keeps a copy of the whole bundle, `bin/Watchtower CLI.app`, and
/// `bin/watchtower`, a relative symlink to its executable, so hook and MCP
/// command lines keep the path they always had. The copy is swapped in only
/// after the daemon is stopped, with an atomic directory swap, so no process
/// ever runs from a file that gets overwritten.
///
/// The store lives in a user-writable directory, so "a file exists there" is
/// not a reason to execute it: `installedPath` hands it out only when the
/// link is the one the store writes and the copy is file-for-file identical
/// to the helper inside the (signed) app.
package enum CLIBinaryStore {
    package enum Outcome: Equatable {
        case installed   // no copy existed; the bundled CLI copied in
        case upToDate    // the copy matches the bundled CLI file for file
        case replaced    // a stale copy replaced (daemon stopped first)
        case failed(String)
    }

    /// The store's directory, `~/Library/Application Support/Watchtower/bin`.
    nonisolated private static var storeDirectory: String {
        NSString("~/Library/Application Support/Watchtower/bin").expandingTildeInPath
    }

    /// Default on-disk location of the store's copy of the helper bundle.
    package nonisolated static var storeBundlePath: String {
        (storeDirectory as NSString).appendingPathComponent(Constants.cliHelperBundleName)
    }

    /// The path callers exec: a symlink to the store bundle's executable.
    package nonisolated static var storeBinaryPath: String {
        (storeDirectory as NSString).appendingPathComponent("watchtower")
    }

    /// The relative target `bin/watchtower` must read, exactly.
    nonisolated private static func linkTarget(for storeBundle: String) -> String {
        ((storeBundle as NSString).lastPathComponent as NSString)
            .appendingPathComponent(Constants.cliHelperExecutable)
    }

    nonisolated private static func executable(in bundle: String) -> String {
        (bundle as NSString).appendingPathComponent(Constants.cliHelperExecutable)
    }

    private static let tmpPrefix = ".watchtower-"
    private static let tmpSuffix = ".tmp"
    nonisolated private static var bundleTmpPrefix: String { ".\(Constants.cliHelperBundleName)." }

    /// The store's symlink if it reads exactly the expected target, the
    /// bundle copy's executable can run, and the copy matches the bundled
    /// helper file for file — nil otherwise (callers fall back to the bundle
    /// / PATH lookup).
    ///
    /// Two rejections matter beyond the obvious tampering case: a copy left
    /// over from an older app version is rejected instead of being executed
    /// as if current, and with **no bundled CLI at all** (`swift run`,
    /// `swift test`) the store is ignored outright so a copy from a past
    /// `make app` cannot shadow the developer's PATH binary.
    package nonisolated static func installedPath(
        storeBundle: String = storeBundlePath,
        storeBinary: String = storeBinaryPath,
        bundle: String? = Constants.bundledCLIBundlePath()
    ) -> String? {
        guard let bundle, storeMatches(storeBundle, storeBinary, bundle) == .match else { return nil }
        return storeBinary
    }

    /// `unreadable` is not a verdict: a file could not be read right now, so
    /// the resolver must not cache it as a rejection.
    private enum StoreMatch { case match, mismatch, unreadable }

    nonisolated private static func storeMatches(_ storeBundle: String, _ storeBinary: String, _ bundle: String) -> StoreMatch {
        guard linkIsExpected(storeBinary, storeBundle),
              FileManager.default.isExecutableFile(atPath: executable(in: storeBundle)) else { return .mismatch }
        guard let expected = bundleDigest(bundle), let actual = bundleDigest(storeBundle) else { return .unreadable }
        return actual == expected ? .match : .mismatch
    }

    /// `storeBinary` is a symlink (`lstat`, not followed) whose target is
    /// exactly the relative path into `storeBundle` the store writes.
    nonisolated private static func linkIsExpected(_ storeBinary: String, _ storeBundle: String) -> Bool {
        var st = stat()
        guard lstat(storeBinary, &st) == 0, (st.st_mode & S_IFMT) == S_IFLNK else { return false }
        return readLink(storeBinary) == linkTarget(for: storeBundle)
    }

    nonisolated private static func readLink(_ path: String) -> String? {
        var buffer = [CChar](repeating: 0, count: Int(PATH_MAX) + 1)
        let count = readlink(path, &buffer, buffer.count - 1)
        guard count >= 0 else { return nil }
        return String(bytes: buffer[0..<count].map { UInt8(bitPattern: $0) }, encoding: .utf8)
    }

    // MARK: - Digest

    /// SHA-256 over the sorted `(relative path, file SHA-256)` of every
    /// regular file in `bundle`, plus `(relative path, link target)` of every
    /// symlink. Relative paths make it independent of where the bundle sits;
    /// nil when the bundle is missing, holds anything else (a fifo, a
    /// device), or a file cannot be read.
    package nonisolated static func bundleDigest(_ bundle: String) -> String? {
        var isDirectory: ObjCBool = false
        guard FileManager.default.fileExists(atPath: bundle, isDirectory: &isDirectory), isDirectory.boolValue,
              let walker = FileManager.default.enumerator(atPath: bundle) else { return nil }
        var entries: [(path: String, line: String)] = []
        while let relative = walker.nextObject() as? String {
            let path = (bundle as NSString).appendingPathComponent(relative)
            var st = stat()
            guard lstat(path, &st) == 0 else { return nil }
            switch st.st_mode & S_IFMT {
            case S_IFDIR: continue
            case S_IFREG:
                guard let hash = sha256(path) else { return nil }
                entries.append((relative, "F\0\(relative)\0\(hash)\n"))
            case S_IFLNK:
                guard let target = readLink(path) else { return nil }
                entries.append((relative, "L\0\(relative)\0\(target)\n"))
            default: return nil
            }
        }
        var hasher = SHA256()
        for entry in entries.sorted(by: { $0.path < $1.path }) {
            hasher.update(data: Data(entry.line.utf8))
        }
        return hex(hasher.finalize())
    }

    // MARK: - Resolver

    /// The store path handed to callers that will EXEC it (`Constants.
    /// findCLIPath`'s ~50 sites). File-for-file identity to the bundled
    /// helper is necessary but not sufficient: the store lives in a
    /// user-writable directory, so a same-uid attacker could rewrite it AFTER
    /// launch and, with a launch-long verdict, hijack every subsequent CLI
    /// spawn in the app's TCC context (a check≠use TOCTOU).
    ///
    /// So the verdict is cached only against the on-disk identity — device,
    /// inode, size, mtime and ctime, re-read on every call — of the symlink
    /// (`lstat`), the store bundle's executable, its
    /// `_CodeSignature/CodeResources` and its `embedded.provisionprofile` —
    /// the files exec and AMFI consult — plus the bundled helper's
    /// executable. Another file of the bundle (its Info.plist, an added
    /// file) rewritten after verification still hits the cached verdict:
    /// nothing at exec reads it, and `installedPath` (the digest) still
    /// catches it. A
    /// write(2)/truncate bumps a file's ctime (which a same-uid process
    /// cannot set back), and a rename-over gives it a new inode, so a bundle
    /// swapped after launch still misses the cache and is re-verified at the
    /// next spawn, while an unchanged one costs a few `stat` calls instead of
    /// a digest of the whole bundle plus a signature check. A store that
    /// changes while it is being verified is neither cached nor handed out.
    ///
    /// The gate is the store bundle's own code signature, validated against
    /// a Team-ID designated requirement pinned to the *running* app's Team ID
    /// (the `UpdateService` mechanism, in-process here). Fail safe: a store
    /// that is unsigned, ad-hoc, or signed by another team — or a dev build
    /// that can't establish its own Team ID — resolves to nil, so the caller
    /// falls back to the signed bundle / PATH and never execs an unverified
    /// store binary. With no bundled CLI (`swift run`/`swift test`) the store
    /// is ignored, so resolution falls through to PATH exactly as before.
    package nonisolated static func resolvedInstalledPath() -> String? {
        // A build with no Team ID can never validate the store: skip the hashing.
        guard let teamID = cachedRunningTeamID() else { return nil }
        return resolvedInstalledPath(
            storeBundle: storeBundlePath,
            storeBinary: storeBinaryPath,
            bundle: Constants.bundledCLIBundlePath()
        ) { signatureIsValid(path: $0, teamID: teamID) }
    }

    /// `resolvedInstalledPath()` over explicit inputs, so tests can drive the
    /// identity cache with unsigned fixtures. `signatureCheck` gets the store
    /// bundle's path and runs only on a cache miss, after the file-for-file
    /// check passed.
    package nonisolated static func resolvedInstalledPath(
        storeBundle: String,
        storeBinary: String,
        bundle: String?,
        signatureCheck: (String) -> Bool
    ) -> String? {
        guard let bundle, let key = VerdictKey(storeBundle: storeBundle, storeBinary: storeBinary, bundle: bundle) else {
            return nil
        }
        if let cached = verdictCache.withLock({ $0 }), cached.key == key {
            return cached.path
        }
        let path: String?
        switch storeMatches(storeBundle, storeBinary, bundle) {
        case .unreadable: return nil // fall back for this call, cache nothing
        case .mismatch: path = nil
        case .match: path = signatureCheck(storeBundle) ? storeBinary : nil
        }
        // Re-stat after verifying: a store that changed while it was being
        // hashed or checked is not the store that passed — never hand it out.
        guard VerdictKey(storeBundle: storeBundle, storeBinary: storeBinary, bundle: bundle) == key else {
            return nil
        }
        let previous = verdictCache.withLock { state -> Verdict? in
            defer { state = Verdict(key: key, path: path) }
            return state
        }
        if path == nil, let previous, previous.key.storeBinary == storeBinary, previous.path != nil {
            NSLog("CLIBinaryStore: the store CLI at %@ changed and failed verification; CLI spawns fall back to the bundle",
                  storeBinary)
        }
        return path
    }

    /// Drops the cached verdict. The identity key already catches every
    /// change `sync()` makes; the explicit drop at its mutation points (and
    /// in tests, between fixtures) keeps a verdict from outliving a store the
    /// app itself just rewrote.
    package nonisolated static func invalidateResolvedPath() {
        verdictCache.withLock { $0 = nil }
    }

    /// The on-disk identity a cached verdict is valid for. ctime is the
    /// load-bearing field: unlike mtime it cannot be set back by a same-uid
    /// process, so any in-place write is visible here.
    private struct FileIdentity: Equatable, Sendable {
        let device: dev_t
        let inode: ino_t
        let size: off_t
        let mtime: timespec
        let ctime: timespec

        /// `followLinks: false` reads the link itself (`lstat`).
        init?(path: String, followLinks: Bool = true) {
            var st = stat()
            guard (followLinks ? stat(path, &st) : lstat(path, &st)) == 0 else { return nil }
            device = st.st_dev
            inode = st.st_ino
            size = st.st_size
            mtime = st.st_mtimespec
            ctime = st.st_ctimespec
        }

        static func == (lhs: Self, rhs: Self) -> Bool {
            lhs.device == rhs.device && lhs.inode == rhs.inode && lhs.size == rhs.size
                && lhs.mtime.tv_sec == rhs.mtime.tv_sec && lhs.mtime.tv_nsec == rhs.mtime.tv_nsec
                && lhs.ctime.tv_sec == rhs.ctime.tv_sec && lhs.ctime.tv_nsec == rhs.ctime.tv_nsec
        }
    }

    private struct VerdictKey: Equatable, Sendable {
        let storeBinary: String
        let link: FileIdentity
        let executable: FileIdentity
        /// Absent in an unsigned or profile-less bundle; their appearing or
        /// changing still misses the cache.
        let codeResources: FileIdentity?
        let profile: FileIdentity?
        let bundlePath: String
        let bundleExecutable: FileIdentity

        /// Nil when the link or either executable is missing.
        init?(storeBundle: String, storeBinary: String, bundle: String) {
            let contents = (storeBundle as NSString).appendingPathComponent("Contents")
            guard let link = FileIdentity(path: storeBinary, followLinks: false),
                  let executable = FileIdentity(path: CLIBinaryStore.executable(in: storeBundle)),
                  let bundleExecutable = FileIdentity(path: CLIBinaryStore.executable(in: bundle)) else { return nil }
            self.storeBinary = storeBinary
            self.link = link
            self.executable = executable
            codeResources = FileIdentity(path: contents + "/_CodeSignature/CodeResources")
            profile = FileIdentity(path: contents + "/embedded.provisionprofile")
            bundlePath = bundle
            self.bundleExecutable = bundleExecutable
        }
    }

    private struct Verdict: Sendable {
        let key: VerdictKey
        let path: String?
    }

    nonisolated private static let verdictCache = OSAllocatedUnfairLock<Verdict?>(initialState: nil)

    nonisolated private static let teamIDCache = OSAllocatedUnfairLock<String?>(initialState: nil)

    /// The running app's Team ID never changes during a launch, so it is read
    /// once — but a nil (an ad-hoc build, or a failed read) is re-read rather
    /// than pinned for the whole launch.
    nonisolated private static func cachedRunningTeamID() -> String? {
        if let cached = teamIDCache.withLock({ $0 }) { return cached }
        let teamID = runningTeamIdentifier()
        if let teamID { teamIDCache.withLock { $0 = teamID } }
        return teamID
    }

    // MARK: - Code-signature validation

    /// True iff the code at `path` (the store's helper bundle) carries a
    /// valid code signature, every architecture and strictly validated,
    /// satisfying a Team-ID designated requirement for `teamID`. Pure over
    /// its inputs so it is unit-testable; `resolvedInstalledPath()` passes
    /// the running app's Team ID. A nil/empty `teamID`, an
    /// unsigned/ad-hoc/foreign bundle, or a missing one all yield false
    /// (fail safe).
    package nonisolated static func signatureIsValid(path: String, teamID: String?) -> Bool {
        guard let teamID, !teamID.isEmpty else { return false }
        // Same requirement string as UpdateService.designatedRequirement.
        let text = "anchor apple generic and certificate leaf[subject.OU] = \"\(teamID)\"" as CFString
        var requirement: SecRequirement?
        guard SecRequirementCreateWithString(text, [], &requirement) == errSecSuccess,
              let requirement else { return false }
        var staticCode: SecStaticCode?
        let url = URL(fileURLWithPath: path) as CFURL
        guard SecStaticCodeCreateWithPath(url, [], &staticCode) == errSecSuccess,
              let staticCode else { return false }
        let flags = SecCSFlags(rawValue: kSecCSCheckAllArchitectures | kSecCSStrictValidate)
        return SecStaticCodeCheckValidity(staticCode, flags, requirement) == errSecSuccess
    }

    /// Team Identifier of the currently running code, read in-process from its
    /// own signature (no `codesign` subprocess — this sits on a hot path). Nil
    /// for ad-hoc/unsigned builds, which fail the signature gate safely.
    package nonisolated static func runningTeamIdentifier() -> String? {
        var code: SecCode?
        guard SecCodeCopySelf([], &code) == errSecSuccess, let code else { return nil }
        var staticCode: SecStaticCode?
        guard SecCodeCopyStaticCode(code, [], &staticCode) == errSecSuccess,
              let staticCode else { return nil }
        var info: CFDictionary?
        guard SecCodeCopySigningInformation(staticCode, SecCSFlags(rawValue: kSecCSSigningInformation), &info) == errSecSuccess,
              let dict = info as? [String: Any],
              let team = dict[kSecCodeInfoTeamIdentifier as String] as? String,
              !team.isEmpty else { return nil }
        return team
    }

    // MARK: - Sync

    /// Bring the store in sync with the bundled helper `bundle`:
    /// 1. compare the digests; when they differ, stop the daemon (only when
    ///    an existing, possibly live, copy is about to be replaced);
    /// 2. copy the bundle to `bin/.Watchtower CLI.app.<uuid>.tmp` and check
    ///    the copy's digest;
    /// 3. swap it in (`renamex_np(RENAME_SWAP)` over an existing copy, else
    ///    `rename`) and remove the old copy;
    /// 4. write the symlink: a temporary link renamed over `bin/watchtower`,
    ///    which also replaces the regular-file CLI of earlier versions.
    /// A failure at any step leaves the previous store usable or empty, never
    /// half of a bundle; `resolvedInstalledPath()` then returns nil and
    /// resolution falls back to the bundle. `afterTempCopy` is a test seam,
    /// run on the temporary copy before it is checked.
    package nonisolated static func sync(
        bundle: String,
        storeBundle: String = storeBundlePath,
        storeBinary: String = storeBinaryPath,
        afterTempCopy: (String) throws -> Void = { _ in },
        stopDaemon: () async -> Void
    ) async -> Outcome {
        let fm = FileManager.default
        guard fm.isExecutableFile(atPath: executable(in: bundle)) else {
            return .failed("bundled CLI missing or not executable in \(bundle)")
        }
        guard let digest = bundleDigest(bundle) else {
            return .failed("cannot read the bundled CLI at \(bundle)")
        }
        let storeDir = (storeBundle as NSString).deletingLastPathComponent
        sweepTemporaries(in: storeDir)

        if bundleDigest(storeBundle) == digest {
            return repairInPlace(storeBundle: storeBundle, storeBinary: storeBinary)
        }

        var st = stat()
        let firstInstall = lstat(storeBundle, &st) != 0 && lstat(storeBinary, &st) != 0
        if !firstInstall { await stopDaemon() }

        let tmp = (storeDir as NSString).appendingPathComponent("\(bundleTmpPrefix)\(UUID().uuidString)\(tmpSuffix)")
        do {
            try fm.createDirectory(atPath: storeDir, withIntermediateDirectories: true)
            try fm.copyItem(atPath: bundle, toPath: tmp)
            try afterTempCopy(tmp)
        } catch {
            try? fm.removeItem(atPath: tmp)
            invalidateResolvedPath()
            return .failed("copying the CLI bundle failed: \(error.localizedDescription)")
        }
        guard bundleDigest(tmp) == digest else {
            try? fm.removeItem(atPath: tmp)
            invalidateResolvedPath()
            return .failed("the copied CLI bundle does not match the bundled one")
        }
        if let failure = swapIn(tmp, over: storeBundle) {
            try? fm.removeItem(atPath: tmp)
            invalidateResolvedPath()
            return .failed(failure)
        }
        let linkFailure = writeLink(storeBinary, to: linkTarget(for: storeBundle))
        invalidateResolvedPath()
        if let linkFailure { return .failed(linkFailure) }
        return firstInstall ? .installed : .replaced
    }

    /// The store's bundle already matches: repair what needs no daemon stop —
    /// a lost exec bit (a mode change leaves the signature intact) and a
    /// missing or retargeted link.
    nonisolated private static func repairInPlace(storeBundle: String, storeBinary: String) -> Outcome {
        let fm = FileManager.default
        let storeExecutable = executable(in: storeBundle)
        if !fm.isExecutableFile(atPath: storeExecutable) {
            do {
                try fm.setAttributes([.posixPermissions: 0o755], ofItemAtPath: storeExecutable)
            } catch {
                return .failed("cannot restore exec permission on \(storeExecutable): \(error.localizedDescription)")
            }
            invalidateResolvedPath()
        }
        if !linkIsExpected(storeBinary, storeBundle) {
            let failure = writeLink(storeBinary, to: linkTarget(for: storeBundle))
            invalidateResolvedPath()
            if let failure { return .failed(failure) }
        }
        return .upToDate
    }

    /// Puts the directory `tmp` at `destination` atomically: swapped with an
    /// existing entry (whose old copy, now at `tmp`, is then removed), or
    /// renamed when there is none. A straggler still running from the old
    /// copy keeps its inodes, so its code signature stays intact.
    nonisolated private static func swapIn(_ tmp: String, over destination: String) -> String? {
        var st = stat()
        if lstat(destination, &st) == 0 {
            guard renamex_np(tmp, destination, UInt32(RENAME_SWAP)) == 0 else {
                return "swapping in \(destination) failed: \(String(cString: strerror(errno)))"
            }
            try? FileManager.default.removeItem(atPath: tmp)
            return nil
        }
        guard rename(tmp, destination) == 0 else {
            return "rename to \(destination) failed: \(String(cString: strerror(errno)))"
        }
        return nil
    }

    /// Points `link` at `target` through a temporary link renamed over it.
    nonisolated private static func writeLink(_ link: String, to target: String) -> String? {
        let dir = (link as NSString).deletingLastPathComponent
        let tmp = (dir as NSString).appendingPathComponent("\(tmpPrefix)link.\(UUID().uuidString)\(tmpSuffix)")
        guard symlink(target, tmp) == 0 else {
            return "creating the CLI link failed: \(String(cString: strerror(errno)))"
        }
        guard rename(tmp, link) == 0 else {
            let err = String(cString: strerror(errno))
            unlink(tmp)
            return "replacing \(link) failed: \(err)"
        }
        return nil
    }

    /// Copies the file `source` over `destination` through a temp file in the
    /// same directory and an atomic rename. Returns the failure, nil on success.
    nonisolated private static func copyIn(from source: String, to destination: String, tag: String) -> String? {
        let fm = FileManager.default
        let dir = (destination as NSString).deletingLastPathComponent
        let tmp = dir + "/\(tmpPrefix)\(tag)\(ProcessInfo.processInfo.processIdentifier)\(tmpSuffix)"
        do {
            try fm.createDirectory(atPath: dir, withIntermediateDirectories: true)
            if fm.fileExists(atPath: tmp) { try fm.removeItem(atPath: tmp) }
            try fm.copyItem(atPath: source, toPath: tmp)
            try fm.setAttributes([.posixPermissions: 0o755], ofItemAtPath: tmp)
        } catch {
            try? fm.removeItem(atPath: tmp)
            return error.localizedDescription
        }
        // rename(2) is atomic and re-points the directory entry: even if a
        // straggler still runs from the old inode, that inode's bytes are
        // never modified, so its code signature stays intact.
        guard rename(tmp, destination) == 0 else {
            let err = String(cString: strerror(errno))
            try? fm.removeItem(atPath: tmp)
            return "rename to \(destination) failed: \(err)"
        }
        return nil
    }

    // MARK: - OCR helper

    /// The `watchtower-ocr` helper's store location: next to the store's
    /// `bin/watchtower` link, where the Go side looks for it
    /// (`extract.ResolveHelperPath`: next to the path it was started as).
    package nonisolated static var storeOCRHelperPath: String {
        (storeDirectory as NSString).appendingPathComponent("watchtower-ocr")
    }

    /// The store's OCR helper if it is executable and byte-identical to the
    /// bundled one (size, then SHA-256), nil otherwise.
    package nonisolated static func installedHelperPath(storeHelper: String, bundleHelper: String) -> String? {
        guard FileManager.default.isExecutableFile(atPath: storeHelper),
              let storeSize = fileSize(storeHelper), storeSize == fileSize(bundleHelper),
              let bundleHash = sha256(bundleHelper), sha256(storeHelper) == bundleHash else { return nil }
        return storeHelper
    }

    /// Bring the store's OCR helper in sync with the bundled one, validated
    /// on its own — independent of the CLI: nothing here can fail or change
    /// the CLI copy, so a helper problem never blocks CLI resolution; the CLI
    /// just reports OCR as unavailable. No daemon stop: the daemon spawns the
    /// helper per attachment, and the atomic rename never modifies a running
    /// helper's inode. When the bundle has no helper or the copy fails, any
    /// store copy is removed rather than left unvalidated.
    package nonisolated static func syncOCRHelper(
        bundleHelper: String?,
        storeHelper: String = storeOCRHelperPath
    ) -> Outcome {
        let fm = FileManager.default
        guard let bundleHelper, fm.isExecutableFile(atPath: bundleHelper) else {
            try? fm.removeItem(atPath: storeHelper)
            return .failed("bundled OCR helper missing or not executable")
        }
        if installedHelperPath(storeHelper: storeHelper, bundleHelper: bundleHelper) != nil {
            return .upToDate
        }
        let firstInstall = !fm.fileExists(atPath: storeHelper)
        if let failure = copyIn(from: bundleHelper, to: storeHelper, tag: "ocr-") {
            try? fm.removeItem(atPath: storeHelper)
            return .failed(failure)
        }
        return firstInstall ? .installed : .replaced
    }

    /// Remove leftovers of a crash between copy and rename: bundle copies
    /// (`.Watchtower CLI.app.<uuid>.tmp`), links and file copies
    /// (`.watchtower-….tmp`). Nothing else ever cleans them up.
    nonisolated private static func sweepTemporaries(in storeDir: String) {
        let fm = FileManager.default
        guard let entries = try? fm.contentsOfDirectory(atPath: storeDir) else { return }
        for name in entries where name.hasSuffix(tmpSuffix)
            && (name.hasPrefix(tmpPrefix) || name.hasPrefix(bundleTmpPrefix)) {
            try? fm.removeItem(atPath: (storeDir as NSString).appendingPathComponent(name))
        }
    }

    nonisolated private static func fileSize(_ path: String) -> Int? {
        guard let attributes = try? FileManager.default.attributesOfItem(atPath: path) else { return nil }
        return attributes[.size] as? Int
    }

    nonisolated private static func sha256(_ path: String) -> String? {
        guard let data = FileManager.default.contents(atPath: path) else { return nil }
        return hex(SHA256.hash(data: data))
    }

    nonisolated private static func hex(_ digest: SHA256.Digest) -> String {
        digest.map { String(format: "%02x", $0) }.joined()
    }
}
