import XCTest
@testable import WatchtowerCore

/// What an agent session gets from `withConfigFile`, run for real: the same
/// agent with the same arguments and environment, plus the config file's name.
/// The host calls it for every session, whatever On This Mac Only says, so
/// nothing else may differ (`HostedTerminalSessionTests` has the request).
final class TerminalLaunchConfigFileTests: XCTestCase {
    private let uuid = "0e5c5d2a-1b3c-4d5e-8f90-a1b2c3d4e5f6"
    private var dir: URL!

    override func setUpWithError() throws {
        dir = FileManager.default.temporaryDirectory.appendingPathComponent("launch-config-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let stub = """
        #!/bin/sh
        for word in "$@"; do echo "arg $word"; done
        /usr/bin/env
        """
        XCTAssertTrue(FileManager.default.createFile(
            atPath: dir.appendingPathComponent("claude").path, contents: Data(stub.utf8), attributes: [.posixPermissions: 0o755]))
    }

    override func tearDown() {
        try? FileManager.default.removeItem(at: dir)
        super.tearDown()
    }

    /// The lines the stub printed, without `_`, which names the last program.
    private func run(_ launch: TerminalLaunch) throws -> [String] {
        let process = Process()
        process.executableURL = URL(fileURLWithPath: launch.executable)
        process.arguments = launch.args.filter { $0 != "-l" } // no profile of this Mac
        process.currentDirectoryURL = dir
        var environment = ["PATH": "\(dir.path):/usr/bin:/bin"]
        for entry in launch.environment {
            let parts = entry.split(separator: "=", maxSplits: 1, omittingEmptySubsequences: false)
            environment[String(parts[0])] = parts.dropFirst().first.map(String.init) ?? ""
        }
        process.environment = environment
        let out = Pipe()
        process.standardOutput = out
        let exited = DispatchSemaphore(value: 0)
        process.terminationHandler = { _ in exited.signal() }
        try process.run()
        if exited.wait(timeout: .now() + 10) == .timedOut {
            process.terminate()
            process.waitUntilExit()
            XCTFail("the launch did not finish")
        }
        let text = String(bytes: out.fileHandleForReading.readDataToEndOfFile(), encoding: .utf8) ?? ""
        return text.split(separator: "\n").map(String.init).filter { !$0.hasPrefix("_=") }
    }

    func testTheAgentDiffersByTheConfigFileOnly() throws {
        for (name, mode, setup) in [
            ("new", .newClaude(uuid: uuid, prompt: "-look at $HOME"), nil),
            ("new, with a setup command", .newClaude(uuid: uuid, prompt: nil), "true"),
            ("resumed", .resumeClaude(uuid: uuid), nil)
        ] as [(String, TerminalLaunch.Mode, String?)] {
            let before = TerminalLaunch.make(shell: "/bin/sh", folder: dir.path, mode: mode, rowID: 7, setup: setup)
            let plain = try run(before)
            XCTAssertTrue(plain.contains("arg \(uuid)"), "\(name): the stub ran: \(plain)")
            let path = "/data/it's \"other\" $HOME.yaml"
            let configured = try run(before.withConfigFile(path))
            XCTAssertEqual(configured.filter { $0.hasPrefix("arg ") }, plain.filter { $0.hasPrefix("arg ") }, name)
            XCTAssertEqual(Set(configured).subtracting(plain), ["\(Constants.configPathEnv)=\(path)"], name)
            XCTAssertEqual(Set(plain).subtracting(configured), [], name)
        }
    }
}
