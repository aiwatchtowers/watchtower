import XCTest
@testable import WatchtowerCore

/// The bundled CLI is the helper bundle `Contents/Helpers/Watchtower CLI.app`
/// (database encryption, spec §5.3): `bundledCLIBundlePath` is that bundle,
/// `bundledCLIPath` its inner executable, and a run with no app bundle
/// (`swift run`/`swift test`) has neither, so resolution falls through to PATH.
final class ConstantsBundledCLITests: XCTestCase {
    private var root: URL!

    override func setUpWithError() throws {
        root = FileManager.default.temporaryDirectory
            .appendingPathComponent("watchtower-bundled-cli-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
    }

    override func tearDownWithError() throws {
        try? FileManager.default.removeItem(at: root)
    }

    /// A fake Watchtower.app with the helper bundle (its executable `exec`
    /// or not) and the compatibility symlink.
    private func makeApp(executable: Bool = true) throws -> URL {
        let app = root.appendingPathComponent("Watchtower.app")
        let helperMacOS = app.appendingPathComponent("Contents/Helpers/Watchtower CLI.app/Contents/MacOS")
        try FileManager.default.createDirectory(at: helperMacOS, withIntermediateDirectories: true)
        let exe = helperMacOS.appendingPathComponent("watchtower")
        try Data("cli".utf8).write(to: exe)
        try FileManager.default.setAttributes([.posixPermissions: executable ? 0o755 : 0o644], ofItemAtPath: exe.path)
        let macOS = app.appendingPathComponent("Contents/MacOS")
        try FileManager.default.createDirectory(at: macOS, withIntermediateDirectories: true)
        try FileManager.default.createSymbolicLink(
            atPath: macOS.appendingPathComponent("watchtower").path,
            withDestinationPath: "../Helpers/Watchtower CLI.app/Contents/MacOS/watchtower")
        return app
    }

    func testBundlePathIsTheHelperBundleWhenItExists() throws {
        let app = try makeApp()
        XCTAssertEqual(
            Constants.bundledCLIBundlePath(appBundle: app),
            app.appendingPathComponent("Contents/Helpers/Watchtower CLI.app").path)
    }

    func testCLIPathIsTheHelperBundlesInnerExecutable() throws {
        let app = try makeApp()
        XCTAssertEqual(
            Constants.bundledCLIPath(appBundle: app),
            app.appendingPathComponent("Contents/Helpers/Watchtower CLI.app/Contents/MacOS/watchtower").path)
    }

    func testBothNilWithoutTheHelperBundle() throws {
        let app = root.appendingPathComponent("Watchtower.app")
        try FileManager.default.createDirectory(
            at: app.appendingPathComponent("Contents/MacOS"), withIntermediateDirectories: true)
        // An old layout's bare CLI in Contents/MacOS is not the helper bundle.
        let bare = app.appendingPathComponent("Contents/MacOS/watchtower")
        try Data("cli".utf8).write(to: bare)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: bare.path)
        XCTAssertNil(Constants.bundledCLIBundlePath(appBundle: app))
        XCTAssertNil(Constants.bundledCLIPath(appBundle: app))
    }

    /// A helper whose executable cannot run is no CLI at all.
    func testBothNilWhenTheInnerExecutableIsNotExecutable() throws {
        let app = try makeApp(executable: false)
        XCTAssertNil(Constants.bundledCLIBundlePath(appBundle: app))
        XCTAssertNil(Constants.bundledCLIPath(appBundle: app))
    }

    /// `swift test` runs from no app bundle: no bundled CLI.
    func testBothNilUnderSwiftTest() {
        XCTAssertNil(Constants.bundledCLIBundlePath())
        XCTAssertNil(Constants.bundledCLIPath())
    }
}
