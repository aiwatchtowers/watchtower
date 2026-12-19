import XCTest
import WatchtowerCore
@testable import WatchtowerDesktop

/// The store keeps a copy of the CLI helper bundle (`bin/Watchtower CLI.app`)
/// and `bin/watchtower`, a relative symlink to its executable (database
/// encryption, spec §5.3). Fixtures are fake bundles in a temp dir.
final class CLIBinaryStoreTests: XCTestCase {
    private var dir: URL!
    private let fm = FileManager.default

    override func setUpWithError() throws {
        dir = fm.temporaryDirectory.appendingPathComponent("cli-store-\(UUID().uuidString)")
        try fm.createDirectory(at: dir, withIntermediateDirectories: true)
        CLIBinaryStore.invalidateResolvedPath()
    }

    override func tearDownWithError() throws {
        try? fm.removeItem(at: dir)
    }

    // MARK: fixtures

    private static let linkTarget = "Watchtower CLI.app/Contents/MacOS/watchtower"

    /// A fake helper bundle at `<dir>/<name>/Watchtower CLI.app`: an Info.plist,
    /// the executable (content `exe`), a code-signature seal, an embedded
    /// profile and a symlink, as a signed helper has.
    @discardableResult
    private func makeBundle(_ name: String = "app", exe: String = "v1") throws -> String {
        let bundle = dir.appendingPathComponent("\(name)/Watchtower CLI.app").path
        try write(bundle + "/Contents/Info.plist", "plist")
        try write(bundle + "/Contents/MacOS/watchtower", exe, executable: true)
        try write(bundle + "/Contents/_CodeSignature/CodeResources", "seal")
        try write(bundle + "/Contents/embedded.provisionprofile", "profile")
        try fm.createSymbolicLink(atPath: bundle + "/Contents/Resources", withDestinationPath: "MacOS")
        return bundle
    }

    private func write(_ path: String, _ content: String, executable: Bool = false) throws {
        try fm.createDirectory(atPath: (path as NSString).deletingLastPathComponent, withIntermediateDirectories: true)
        try Data(content.utf8).write(to: URL(fileURLWithPath: path))
        try fm.setAttributes([.posixPermissions: executable ? 0o755 : 0o644], ofItemAtPath: path)
    }

    /// Rewrites a file in place (same inode), as a same-uid attacker could.
    private func rewriteInPlace(_ path: String, _ content: String) throws {
        let handle = try FileHandle(forWritingTo: URL(fileURLWithPath: path))
        try handle.truncate(atOffset: 0)
        try handle.write(contentsOf: Data(content.utf8))
        try handle.close()
    }

    /// The store paths; the bin dir does not exist yet — sync must create it.
    private var storeBundle: String { dir.appendingPathComponent("store/bin/Watchtower CLI.app").path }
    private var storeBinary: String { dir.appendingPathComponent("store/bin/watchtower").path }
    private var storeDir: String { dir.appendingPathComponent("store/bin").path }

    private func sync(_ bundle: String, stop: () async -> Void = {}) async -> CLIBinaryStore.Outcome {
        await CLIBinaryStore.sync(bundle: bundle, storeBundle: storeBundle, storeBinary: storeBinary, stopDaemon: stop)
    }

    private func installed(_ bundle: String?) -> String? {
        CLIBinaryStore.installedPath(storeBundle: storeBundle, storeBinary: storeBinary, bundle: bundle)
    }

    private func resolved(_ bundle: String?, _ check: (String) -> Bool) -> String? {
        CLIBinaryStore.resolvedInstalledPath(
            storeBundle: storeBundle, storeBinary: storeBinary, bundle: bundle, signatureCheck: check)
    }

    private func storeExecutableContent() -> String? {
        try? String(contentsOfFile: storeBinary, encoding: .utf8)
    }

    // MARK: store paths

    func testStorePathsSitTogetherInBin() {
        XCTAssertEqual((CLIBinaryStore.storeBundlePath as NSString).lastPathComponent, "Watchtower CLI.app")
        XCTAssertEqual((CLIBinaryStore.storeBinaryPath as NSString).lastPathComponent, "watchtower")
        XCTAssertEqual(
            (CLIBinaryStore.storeBundlePath as NSString).deletingLastPathComponent,
            (CLIBinaryStore.storeBinaryPath as NSString).deletingLastPathComponent)
        XCTAssertTrue(CLIBinaryStore.storeBinaryPath.hasSuffix("/Application Support/Watchtower/bin/watchtower"))
    }

    // MARK: sync

    func testSyncCopiesBundleAndLinks() async throws {
        let bundle = try makeBundle()
        var stopped = false
        let outcome = await sync(bundle) { stopped = true }
        XCTAssertEqual(outcome, .installed)
        XCTAssertFalse(stopped, "nothing existed in the store, nothing could be running from it")
        XCTAssertEqual(CLIBinaryStore.bundleDigest(storeBundle), CLIBinaryStore.bundleDigest(bundle))
        XCTAssertEqual(try fm.destinationOfSymbolicLink(atPath: storeBinary), Self.linkTarget)
        XCTAssertEqual(storeExecutableContent(), "v1", "the link reaches the copied executable")
        XCTAssertTrue(fm.isExecutableFile(atPath: storeBinary))
        XCTAssertEqual(
            try fm.destinationOfSymbolicLink(atPath: storeBundle + "/Contents/Resources"), "MacOS",
            "symlinks inside the bundle are copied as symlinks")
        XCTAssertEqual(installed(bundle), storeBinary)
        XCTAssertEqual(try fm.contentsOfDirectory(atPath: storeDir).sorted(), ["Watchtower CLI.app", "watchtower"],
                       "no temporary is left behind")
    }

    /// The first launch after the update finds today's regular-file CLI at
    /// `bin/watchtower`: it may back a live daemon, so the daemon stops, and
    /// the file becomes the symlink.
    func testSyncReplacesLegacyRegularFile() async throws {
        let bundle = try makeBundle()
        try write(storeBinary, "legacy cli", executable: true)
        var contentSeenByStop: String?
        let outcome = await sync(bundle) { contentSeenByStop = self.storeExecutableContent() }
        XCTAssertEqual(outcome, .replaced)
        XCTAssertEqual(contentSeenByStop, "legacy cli", "the daemon stops before the legacy file is replaced")
        XCTAssertEqual(try fm.destinationOfSymbolicLink(atPath: storeBinary), Self.linkTarget)
        XCTAssertEqual(storeExecutableContent(), "v1")
        XCTAssertEqual(installed(bundle), storeBinary)
    }

    func testMatchingDigestIsNoOp() async throws {
        let bundle = try makeBundle()
        _ = await sync(bundle)
        var stopped = false
        let outcome = await sync(bundle) { stopped = true }
        XCTAssertEqual(outcome, .upToDate)
        XCTAssertFalse(stopped)
    }

    func testStaleBundleStopsDaemonBeforeTheSwap() async throws {
        _ = await sync(try makeBundle("old", exe: "v1"))
        let bundle = try makeBundle("new", exe: "v2")
        var contentSeenByStop: String?
        let outcome = await sync(bundle) { contentSeenByStop = self.storeExecutableContent() }
        XCTAssertEqual(outcome, .replaced)
        XCTAssertEqual(contentSeenByStop, "v1", "the swap must happen strictly after the daemon stop")
        XCTAssertEqual(storeExecutableContent(), "v2")
        XCTAssertEqual(installed(bundle), storeBinary)
        XCTAssertEqual(try fm.contentsOfDirectory(atPath: storeDir).sorted(), ["Watchtower CLI.app", "watchtower"],
                       "the old bundle is removed after the swap")
    }

    /// A failure after the temporary copy is written (here: the copy no
    /// longer matches the bundle, then a thrown fault) leaves the previous
    /// store exactly as it was, and no temporary behind.
    func testSyncSwapIsAtomicOnFailure() async throws {
        let old = try makeBundle("old", exe: "v1")
        _ = await sync(old)
        let new = try makeBundle("new", exe: "v2")

        let tampered = await CLIBinaryStore.sync(
            bundle: new, storeBundle: storeBundle, storeBinary: storeBinary,
            afterTempCopy: { tmp in try Data("extra".utf8).write(to: URL(fileURLWithPath: tmp + "/Contents/extra")) },
            stopDaemon: {})
        guard case .failed = tampered else { return XCTFail("expected .failed, got \(tampered)") }

        struct Fault: Error {}
        let thrown = await CLIBinaryStore.sync(
            bundle: new, storeBundle: storeBundle, storeBinary: storeBinary,
            afterTempCopy: { _ in throw Fault() }, stopDaemon: {})
        guard case .failed = thrown else { return XCTFail("expected .failed, got \(thrown)") }

        XCTAssertEqual(storeExecutableContent(), "v1")
        XCTAssertEqual(CLIBinaryStore.bundleDigest(storeBundle), CLIBinaryStore.bundleDigest(old))
        XCTAssertEqual(installed(old), storeBinary, "the previous store is still usable")
        XCTAssertNil(installed(new), "and it is not mistaken for the new build")
        XCTAssertEqual(try fm.contentsOfDirectory(atPath: storeDir).sorted(), ["Watchtower CLI.app", "watchtower"])
    }

    /// The swap itself fails (the bin dir turns read-only after the copy, so
    /// `renamex_np` is refused): the previous store stays as it was.
    func testSyncKeepsTheOldStoreWhenTheSwapFails() async throws {
        let old = try makeBundle("old", exe: "v1")
        _ = await sync(old)
        let new = try makeBundle("new", exe: "v2")
        defer { try? fm.setAttributes([.posixPermissions: 0o755], ofItemAtPath: storeDir) }
        let outcome = await CLIBinaryStore.sync(
            bundle: new, storeBundle: storeBundle, storeBinary: storeBinary,
            afterTempCopy: { _ in try self.fm.setAttributes([.posixPermissions: 0o500], ofItemAtPath: self.storeDir) },
            stopDaemon: {})
        guard case .failed = outcome else { return XCTFail("expected .failed, got \(outcome)") }
        try fm.setAttributes([.posixPermissions: 0o755], ofItemAtPath: storeDir)
        XCTAssertEqual(storeExecutableContent(), "v1")
        XCTAssertEqual(installed(old), storeBinary, "the previous store is still usable")
        XCTAssertNil(installed(new))
    }

    /// The link cannot be written after a successful swap (a directory sits
    /// at `bin/watchtower`): the new bundle is in place but nothing is handed
    /// out — the store is empty, never half a bundle, and resolution falls
    /// back to the app's bundle.
    func testSyncHandsOutNothingWhenTheLinkFailsAfterTheSwap() async throws {
        _ = await sync(try makeBundle("old", exe: "v1"))
        try fm.removeItem(atPath: storeBinary)
        try write(storeBinary + "/occupied", "x")
        let new = try makeBundle("new", exe: "v2")
        let outcome = await sync(new)
        guard case .failed = outcome else { return XCTFail("expected .failed, got \(outcome)") }
        XCTAssertEqual(CLIBinaryStore.bundleDigest(storeBundle), CLIBinaryStore.bundleDigest(new),
                       "the swap happened before the link failed")
        XCTAssertNil(installed(new))
        XCTAssertNil(resolved(new) { _ in true })
        XCTAssertEqual(try fm.contentsOfDirectory(atPath: storeDir).sorted(), ["Watchtower CLI.app", "watchtower"],
                       "no temporary link is left behind")
    }

    func testMissingBundleFailsAndLeavesStoreUntouched() async throws {
        let bundle = try makeBundle()
        _ = await sync(bundle)
        let outcome = await sync(dir.appendingPathComponent("nope/Watchtower CLI.app").path)
        guard case .failed = outcome else { return XCTFail("expected .failed, got \(outcome)") }
        XCTAssertEqual(installed(bundle), storeBinary)
    }

    /// The store's parent is a regular file: nothing can be created there.
    func testCopyFailureReportsFailed() async throws {
        let bundle = try makeBundle()
        let blocking = dir.appendingPathComponent("blocked").path
        try write(blocking, "not a directory")
        let outcome = await CLIBinaryStore.sync(
            bundle: bundle, storeBundle: blocking + "/bin/Watchtower CLI.app",
            storeBinary: blocking + "/bin/watchtower") {}
        guard case .failed = outcome else { return XCTFail("expected .failed, got \(outcome)") }
        XCTAssertEqual(try String(contentsOfFile: blocking, encoding: .utf8), "not a directory")
    }

    /// Same bundle, but the link is gone or points elsewhere: the link is
    /// rewritten without a daemon stop (nothing a process runs is replaced).
    func testSyncRepairsTheLinkWithoutStoppingTheDaemon() async throws {
        let bundle = try makeBundle()
        _ = await sync(bundle)
        try fm.removeItem(atPath: storeBinary)
        try fm.createSymbolicLink(atPath: storeBinary, withDestinationPath: "/tmp/elsewhere")
        let outcome = await sync(bundle) { XCTFail("nothing is being replaced — the daemon must not be stopped") }
        XCTAssertEqual(outcome, .upToDate)
        XCTAssertEqual(try fm.destinationOfSymbolicLink(atPath: storeBinary), Self.linkTarget)
        XCTAssertEqual(installed(bundle), storeBinary)
    }

    /// Same bytes, lost exec bit: reporting `.upToDate` would leave a store
    /// nothing can run. Repair it instead.
    func testExecBitIsRepairedInsteadOfReportedUpToDate() async throws {
        let bundle = try makeBundle()
        _ = await sync(bundle)
        try fm.setAttributes([.posixPermissions: 0o644], ofItemAtPath: storeBundle + "/Contents/MacOS/watchtower")
        XCTAssertNil(installed(bundle), "precondition: a store that cannot run is not handed out")
        let outcome = await sync(bundle) { XCTFail("nothing is being replaced — the daemon must not be stopped") }
        XCTAssertEqual(outcome, .upToDate)
        XCTAssertEqual(installed(bundle), storeBinary)
    }

    /// A crash between copy and swap strands temporaries that nothing else
    /// removes: a bundle copy, a link, and today's file copies.
    func testSyncSweepsStaleTemporaries() async throws {
        let bundle = try makeBundle()
        let litter = [
            storeDir + "/.Watchtower CLI.app.\(UUID().uuidString).tmp",
            storeDir + "/.watchtower-link.\(UUID().uuidString).tmp",
            storeDir + "/.watchtower-99999.tmp"
        ]
        try write(litter[0] + "/Contents/MacOS/watchtower", "half-copied")
        try fm.createSymbolicLink(atPath: litter[1], withDestinationPath: Self.linkTarget)
        try write(litter[2], "half-copied")
        _ = await sync(bundle)
        for path in litter {
            XCTAssertNil(try? fm.attributesOfItem(atPath: path), "\(path) is swept")
        }
        XCTAssertEqual(installed(bundle), storeBinary)
    }

    // MARK: digest

    func testDigestIsStableAcrossCopies() throws {
        let a = try makeBundle("a")
        let b = try makeBundle("b")
        XCTAssertNotNil(CLIBinaryStore.bundleDigest(a))
        XCTAssertEqual(CLIBinaryStore.bundleDigest(a), CLIBinaryStore.bundleDigest(b),
                       "the digest is over relative paths, not where the bundle sits")
        XCTAssertNil(CLIBinaryStore.bundleDigest(dir.appendingPathComponent("missing").path))
    }

    func testDigestChangesWithAnyFile() throws {
        let bundle = try makeBundle()
        var seen: Set<String> = [try XCTUnwrap(CLIBinaryStore.bundleDigest(bundle))]
        func assertChanged(_ what: String, file: StaticString = #filePath, line: UInt = #line) throws {
            let digest = try XCTUnwrap(CLIBinaryStore.bundleDigest(bundle), file: file, line: line)
            XCTAssertFalse(seen.contains(digest), "\(what) changes the digest", file: file, line: line)
            seen.insert(digest)
        }
        try rewriteInPlace(bundle + "/Contents/Info.plist", "plisT")
        try assertChanged("an Info.plist byte")
        try rewriteInPlace(bundle + "/Contents/_CodeSignature/CodeResources", "seaL")
        try assertChanged("the seal")
        try rewriteInPlace(bundle + "/Contents/embedded.provisionprofile", "profilE")
        try assertChanged("the profile")
        try rewriteInPlace(bundle + "/Contents/MacOS/watchtower", "v2")
        try assertChanged("the executable")
        try write(bundle + "/Contents/added", "")
        try assertChanged("an added file")
        try fm.removeItem(atPath: bundle + "/Contents/Resources")
        try fm.createSymbolicLink(atPath: bundle + "/Contents/Resources", withDestinationPath: "_CodeSignature")
        try assertChanged("a symlink's target")
        try fm.moveItem(atPath: bundle + "/Contents/added", toPath: bundle + "/Contents/renamed")
        try assertChanged("a renamed file")
    }

    // MARK: installedPath

    func testInstalledPathNilWhenMissing() throws {
        XCTAssertNil(installed(try makeBundle()))
    }

    func testInstalledPathRejectsRetargetedSymlink() async throws {
        let bundle = try makeBundle()
        _ = await sync(bundle)
        // The same executable, through an absolute path: still not the link
        // the store wrote.
        try fm.removeItem(atPath: storeBinary)
        try fm.createSymbolicLink(atPath: storeBinary, withDestinationPath: storeBundle + "/Contents/MacOS/watchtower")
        XCTAssertNil(installed(bundle))
        // A matching-looking executable elsewhere.
        try write(storeDir + "/other", "v1", executable: true)
        try fm.removeItem(atPath: storeBinary)
        try fm.createSymbolicLink(atPath: storeBinary, withDestinationPath: "other")
        XCTAssertNil(installed(bundle))
        // A regular file with the right bytes is not the link either.
        try fm.removeItem(atPath: storeBinary)
        try write(storeBinary, "v1", executable: true)
        XCTAssertNil(installed(bundle))
    }

    /// The TOCTOU case: the store is user-writable, so any file of the
    /// bundle rewritten after the sync must fail the check — the cached
    /// verdict included.
    func testInstalledPathRejectsModifiedInnerFile() async throws {
        let bundle = try makeBundle()
        _ = await sync(bundle)
        XCTAssertEqual(resolved(bundle) { _ in true }, storeBinary)
        try rewriteInPlace(storeBundle + "/Contents/MacOS/watchtower", "v9")
        XCTAssertNil(installed(bundle))
        XCTAssertNil(resolved(bundle) { _ in true }, "the cached verdict is not handed out for a rewritten executable")

        _ = await sync(bundle)
        CLIBinaryStore.invalidateResolvedPath()
        XCTAssertEqual(resolved(bundle) { _ in true }, storeBinary)
        try rewriteInPlace(storeBundle + "/Contents/Info.plist", "plisT")
        XCTAssertNil(installed(bundle), "every file of the bundle counts, not just the executable")
        XCTAssertEqual(resolved(bundle) { _ in true }, storeBinary,
                       "by design the cache keys only on the files exec and AMFI read; the Info.plist is not one")
    }

    func testInstalledPathRejectsNonExecutableCopy() async throws {
        let bundle = try makeBundle()
        _ = await sync(bundle)
        try fm.setAttributes([.posixPermissions: 0o644], ofItemAtPath: storeBundle + "/Contents/MacOS/watchtower")
        XCTAssertNil(installed(bundle))
    }

    /// `swift run` / `swift test` have no bundled CLI. A store left by a past
    /// `make app` must not shadow the developer's PATH binary.
    func testNoBundledCLIIgnoresStore() async throws {
        let bundle = try makeBundle()
        _ = await sync(bundle)
        XCTAssertEqual(installed(bundle), storeBinary, "precondition")
        XCTAssertNil(installed(nil))
        XCTAssertNil(resolved(nil) { _ in true })
        XCTAssertNil(CLIBinaryStore.installedPath(), "under swift test there is no bundled CLI")
    }

    // MARK: OCR helper (watchtower-ocr, copied next to the store's symlink)

    private var storeHelper: String { storeDir + "/watchtower-ocr" }

    private func makeHelper(_ content: String) throws -> String {
        let path = dir.appendingPathComponent("bundle-ocr").path
        try write(path, content, executable: true)
        return path
    }

    func testOCRHelperPathSitsNextToTheStoredCLI() {
        XCTAssertEqual(
            (CLIBinaryStore.storeOCRHelperPath as NSString).deletingLastPathComponent,
            (CLIBinaryStore.storeBinaryPath as NSString).deletingLastPathComponent)
        XCTAssertEqual((CLIBinaryStore.storeOCRHelperPath as NSString).lastPathComponent, "watchtower-ocr")
    }

    func testOCRHelperCopiedThenUpToDate() throws {
        let bundleHelper = try makeHelper("ocr-v1")
        XCTAssertEqual(CLIBinaryStore.syncOCRHelper(bundleHelper: bundleHelper, storeHelper: storeHelper), .installed)
        XCTAssertTrue(fm.isExecutableFile(atPath: storeHelper))
        XCTAssertEqual(try String(contentsOfFile: storeHelper, encoding: .utf8), "ocr-v1")
        XCTAssertEqual(CLIBinaryStore.syncOCRHelper(bundleHelper: bundleHelper, storeHelper: storeHelper), .upToDate)
        XCTAssertEqual(CLIBinaryStore.installedHelperPath(storeHelper: storeHelper, bundleHelper: bundleHelper), storeHelper)
    }

    /// Same size, different bytes: caught by the hash and replaced.
    func testOCRHelperMismatchIsReplaced() throws {
        let bundleHelper = try makeHelper("ocr-v2")
        try write(storeHelper, "ocr-XX", executable: true)
        XCTAssertEqual(CLIBinaryStore.syncOCRHelper(bundleHelper: bundleHelper, storeHelper: storeHelper), .replaced)
        XCTAssertEqual(try String(contentsOfFile: storeHelper, encoding: .utf8), "ocr-v2")
    }

    /// No helper in the bundle (an older build): a store copy can no longer
    /// be validated, so it is removed.
    func testOCRHelperMissingFromBundleRemovesStoreCopy() throws {
        try write(storeHelper, "stale")
        let outcome = CLIBinaryStore.syncOCRHelper(bundleHelper: nil, storeHelper: storeHelper)
        guard case .failed = outcome else { return XCTFail("expected .failed, got \(outcome)") }
        XCTAssertFalse(fm.fileExists(atPath: storeHelper))
    }

    /// A helper that cannot be synced leaves no mismatched copy behind.
    func testOCRHelperCopyFailureRemovesMismatchedCopy() throws {
        let bundleHelper = try makeHelper("ocr-v2")
        try write(storeHelper, "ocr-v1-old", executable: true)
        // A read-only store dir: the temp copy cannot be created.
        try fm.setAttributes([.posixPermissions: 0o500], ofItemAtPath: storeDir)
        defer { try? fm.setAttributes([.posixPermissions: 0o755], ofItemAtPath: storeDir) }
        let outcome = CLIBinaryStore.syncOCRHelper(bundleHelper: bundleHelper, storeHelper: storeHelper)
        guard case .failed = outcome else { return XCTFail("expected .failed, got \(outcome)") }
        XCTAssertNil(CLIBinaryStore.installedHelperPath(storeHelper: storeHelper, bundleHelper: bundleHelper),
                     "whatever is left is not a validated helper")
    }

    /// The CLI and the helper are validated independently.
    func testOCRHelperMismatchLeavesCLIResolutionIntact() async throws {
        let bundle = try makeBundle()
        _ = await sync(bundle)
        try write(storeHelper, "tampered", executable: true)
        XCTAssertEqual(installed(bundle), storeBinary)
        let outcome = CLIBinaryStore.syncOCRHelper(bundleHelper: nil, storeHelper: storeHelper)
        guard case .failed = outcome else { return XCTFail("expected .failed, got \(outcome)") }
        XCTAssertEqual(installed(bundle), storeBinary)
        XCTAssertEqual(storeExecutableContent(), "v1", "the CLI copy is untouched")
    }

    // MARK: signature gate

    func testSignatureIsValidRejectsMissingTeamID() throws {
        let bundle = try makeBundle()
        XCTAssertFalse(CLIBinaryStore.signatureIsValid(path: bundle, teamID: nil))
        XCTAssertFalse(CLIBinaryStore.signatureIsValid(path: bundle, teamID: ""))
    }

    /// A fake bundle is not code-signed by our team.
    func testSignatureIsValidRejectsUnsignedBundle() throws {
        XCTAssertFalse(CLIBinaryStore.signatureIsValid(path: try makeBundle(), teamID: "ABCDE12345"))
    }

    func testSignatureIsValidRejectsMissingBundle() {
        let missing = dir.appendingPathComponent("does-not-exist").path
        XCTAssertFalse(CLIBinaryStore.signatureIsValid(path: missing, teamID: "ABCDE12345"))
    }

    func testSignatureCheckRunsOnTheStoreBundle() async throws {
        let bundle = try makeBundle()
        _ = await sync(bundle)
        var checked: [String] = []
        XCTAssertEqual(resolved(bundle) { checked.append($0); return true }, storeBinary)
        XCTAssertEqual(checked, [storeBundle])
    }

    // MARK: resolver verdict cache

    private func makeValidatedStore(exe: String = "v1") async throws -> String {
        let bundle = try makeBundle(exe: exe)
        _ = await sync(bundle)
        CLIBinaryStore.invalidateResolvedPath()
        return bundle
    }

    func testResolverReusesVerdictWhileFilesAreUnchanged() async throws {
        let bundle = try await makeValidatedStore()
        var checks = 0
        for _ in 0..<3 {
            XCTAssertEqual(resolved(bundle) { _ in checks += 1; return true }, storeBinary)
        }
        XCTAssertEqual(checks, 1, "an unchanged store must not be re-hashed and re-verified per call")
    }

    /// The cache keys on the link, the executable, the seal and the profile:
    /// a same-bytes rewrite of any of them, or a link replaced by an equal
    /// one, is re-verified.
    func testCacheMissesOnCodeResourcesChange() async throws {
        let bundle = try await makeValidatedStore()
        var checks = 0
        let check: (String) -> Bool = { _ in checks += 1; return true }
        XCTAssertEqual(resolved(bundle, check), storeBinary)
        XCTAssertEqual(checks, 1)

        try rewriteInPlace(storeBundle + "/Contents/_CodeSignature/CodeResources", "seal")
        XCTAssertEqual(resolved(bundle, check), storeBinary)
        XCTAssertEqual(checks, 2, "a rewritten seal is re-verified")

        try rewriteInPlace(storeBundle + "/Contents/embedded.provisionprofile", "profile")
        XCTAssertEqual(resolved(bundle, check), storeBinary)
        XCTAssertEqual(checks, 3, "a rewritten profile is re-verified")

        try rewriteInPlace(storeBundle + "/Contents/MacOS/watchtower", "v1")
        XCTAssertEqual(resolved(bundle, check), storeBinary)
        XCTAssertEqual(checks, 4, "a rewritten executable is re-verified")

        try fm.removeItem(atPath: storeBinary)
        try fm.createSymbolicLink(atPath: storeBinary, withDestinationPath: Self.linkTarget)
        XCTAssertEqual(resolved(bundle, check), storeBinary)
        XCTAssertEqual(checks, 5, "a replaced link is re-verified")
    }

    func testResolverRejectsBundleRenamedOverAfterVerification() async throws {
        let bundle = try await makeValidatedStore()
        XCTAssertEqual(resolved(bundle) { _ in true }, storeBinary)
        let swapped = try makeBundle("swapped")
        try fm.removeItem(atPath: storeBundle)
        try fm.moveItem(atPath: swapped, toPath: storeBundle)
        // Same bytes, but the new bundle fails the signature gate: the cached
        // verdict for the old one must not be handed out.
        XCTAssertNil(resolved(bundle) { _ in false })
    }

    func testResolverCachesARejectionUntilTheStoreChanges() async throws {
        let bundle = try await makeValidatedStore()
        var checks = 0
        let reject: (String) -> Bool = { _ in checks += 1; return false }
        XCTAssertNil(resolved(bundle, reject))
        XCTAssertNil(resolved(bundle, reject))
        XCTAssertEqual(checks, 1)
        CLIBinaryStore.invalidateResolvedPath()
        XCTAssertEqual(resolved(bundle) { _ in true }, storeBinary)
    }

    /// A store rewritten while it is being verified is neither handed out nor cached.
    func testResolverRejectsStoreChangedDuringVerification() async throws {
        let bundle = try await makeValidatedStore()
        let rewriteDuringCheck: (String) -> Bool = { path in
            try? self.rewriteInPlace(path + "/Contents/MacOS/watchtower", "v1")
            return true
        }
        XCTAssertNil(resolved(bundle, rewriteDuringCheck))
        var checks = 0
        XCTAssertEqual(resolved(bundle) { _ in checks += 1; return true }, storeBinary)
        XCTAssertEqual(checks, 1, "the mid-check verdict must not have been cached")
    }

    func testResolverNilWithoutStore() async throws {
        let bundle = try await makeValidatedStore()
        try fm.removeItem(atPath: storeBinary)
        XCTAssertNil(resolved(bundle) { _ in true })
    }

    /// A cache hit costs a few stats, not a digest of the whole bundle
    /// (an 8 MB executable here; the shipped CLI is ~35 MB).
    func testResolverCacheHitIsCheaperThanVerification() async throws {
        let bundle = try await makeValidatedStore(exe: String(repeating: "x", count: 8 * 1024 * 1024))
        let clock = ContinuousClock()
        let cold = clock.measure { _ = resolved(bundle) { _ in true } }
        let warm = clock.measure {
            for _ in 0..<100 { _ = resolved(bundle) { _ in true } }
        }
        print("CLIBinaryStore resolve 8 MB: cold \(cold), warm \(warm / 100) per call")
        XCTAssertLessThan(warm / 100, cold / 10)
    }
}
