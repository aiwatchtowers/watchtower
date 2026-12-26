import Darwin
import Foundation

/// The Go half of the Go↔Swift interop tests: `internal/sqlcipher/cmd/interop`,
/// built from this checkout once per process and run as a child in its own
/// process group. `SQLCipherInteropTests` (Core) and
/// `DatabaseManagerKeyedTests` (app) share it.
///
/// Every process it starts is tracked in `live`; a test class calls
/// `reapAll()` in its tearDown and `removeBuiltHelper()` in its class
/// tearDown, so no helper or `go build` child outlives the run.
package enum GoInteropHelper {
    /// No Go toolchain is on PATH and `WATCHTOWER_REQUIRE_GO` is not `1`: the
    /// caller skips (`XCTSkip`). Under `WATCHTOWER_REQUIRE_GO=1` (the CI
    /// Swift Test job) a missing toolchain is a `Failure` instead.
    package struct Unavailable: Error, CustomStringConvertible {
        package let description: String
    }

    package struct Failure: Error, CustomStringConvertible {
        package let description: String
        package init(_ description: String) { self.description = description }
    }

    package struct ProcessResult {
        package let status: Int32
        package let stdout: String
        package let stderr: String
    }

    /// The processes started through this helper that are still running.
    package static let live = LiveGroups()

    private static let lock = NSLock()
    nonisolated(unsafe) private static var helper: Result<URL, Error>?

    private static var repoRoot: URL {
        URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Support
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerDesktop
            .deletingLastPathComponent()
    }

    private static func goTool() -> String? {
        let path = ProcessInfo.processInfo.environment["PATH"] ?? ""
        let dirs = path.split(separator: ":").map(String.init) + ["/opt/homebrew/bin", "/usr/local/go/bin", "/usr/local/bin"]
        return dirs.map { $0 + "/go" }.first { FileManager.default.isExecutableFile(atPath: $0) }
    }

    /// Builds the helper once (until `removeBuiltHelper`). The first build
    /// after a clean Go cache compiles the amalgamation, hence the long
    /// timeout. The result, a failure included, is kept: one class never
    /// pays for a failing build twice.
    package static func builtHelper() throws -> URL {
        try lock.withLock {
            if let helper { return try helper.get() }
            let result = Result { () throws -> URL in
                guard let go = goTool() else {
                    if ProcessInfo.processInfo.environment["WATCHTOWER_REQUIRE_GO"] == "1" {
                        throw Failure("WATCHTOWER_REQUIRE_GO=1 but no Go toolchain is on PATH")
                    }
                    throw Unavailable(description: "no Go toolchain to build internal/sqlcipher/cmd/interop")
                }
                let out = FileManager.default.temporaryDirectory
                    .appendingPathComponent("sqlcipher-interop-\(UUID().uuidString)/interop")
                var env = ProcessInfo.processInfo.environment
                env["CGO_ENABLED"] = "1"
                let build = try runProcess(
                    URL(fileURLWithPath: go), ["build", "-o", out.path, "./internal/sqlcipher/cmd/interop"],
                    cwd: repoRoot, env: env, timeout: 600)
                guard build.status == 0 else {
                    throw Failure("go build failed (\(build.status)): \(build.stderr)\(build.stdout)")
                }
                return out
            }
            helper = result
            return try result.get()
        }
    }

    /// Deletes the built helper; the next `builtHelper()` builds again.
    package static func removeBuiltHelper() {
        lock.withLock {
            if case let .success(binary)? = helper {
                try? FileManager.default.removeItem(at: binary.deletingLastPathComponent())
            }
            helper = nil
        }
    }

    /// Runs `interop <args>` in `cwd`.
    package static func run(_ args: [String], cwd: URL, timeout: TimeInterval = 120) throws -> ProcessResult {
        try runProcess(try builtHelper(), args, cwd: cwd, env: nil, timeout: timeout)
    }

    /// Runs `interop <args>` and returns its JSON object; a non-zero exit
    /// throws with the helper's output.
    package static func json(_ args: [String], cwd: URL) throws -> [String: Any] {
        let result = try run(args, cwd: cwd)
        guard result.status == 0 else {
            throw Failure("interop \(args.first ?? "") exited \(result.status): \(result.stdout)\(result.stderr)")
        }
        let object = try JSONSerialization.jsonObject(with: Data(result.stdout.utf8))
        guard let dictionary = object as? [String: Any] else {
            throw Failure("interop printed \(result.stdout)")
        }
        return dictionary
    }

    /// Runs one process to completion with a timeout, in its own process
    /// group. Output goes to files, so a full pipe never blocks the child; on
    /// timeout the whole group is stopped and reaped (`terminateGroup`)
    /// before the error is thrown, so `go build`'s compile and cgo children
    /// never outlive it.
    package static func runProcess(
        _ executable: URL,
        _ args: [String],
        cwd: URL,
        env: [String: String]?,
        timeout: TimeInterval
    ) throws -> ProcessResult {
        let logs = FileManager.default.temporaryDirectory.appendingPathComponent("interop-log-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: logs, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: logs) }
        let outURL = logs.appendingPathComponent("out")
        let errURL = logs.appendingPathComponent("err")

        let process = try GroupProcess.spawn(
            executable, args, cwd: cwd, env: env ?? ProcessInfo.processInfo.environment, stdout: outURL, stderr: errURL)
        live.add(process)
        defer { live.remove(process) }
        guard process.waitOrTerminateGroup(timeout: timeout) else {
            throw Failure("\(executable.lastPathComponent) \(args.joined(separator: " ")) timed out after \(Int(timeout)) s")
        }
        return ProcessResult(status: process.exitStatus, stdout: readLog(outURL), stderr: readLog(errURL))
    }

    /// A log file's text, or a visible marker when it cannot be read.
    private static func readLog(_ url: URL) -> String {
        do {
            return try String(contentsOf: url, encoding: .utf8)
        } catch {
            return "<unreadable: \(error)>"
        }
    }
}

/// A child process spawned as the leader of its own process group, so a
/// timeout or tearDown stops everything it started. One detached thread is
/// its only reaper (`waitpid`); everyone else waits on `exited`.
package final class GroupProcess: @unchecked Sendable {
    package let pid: pid_t
    private let exited = DispatchGroup()
    private let lock = NSLock()
    private var status: Int32?

    private init(pid: pid_t) {
        self.pid = pid
        exited.enter()
        Thread.detachNewThread { [self] in
            var raw: Int32 = 0
            while waitpid(pid, &raw, 0) == -1, errno == EINTR {}
            lock.withLock { status = raw }
            exited.leave()
        }
    }

    package var isRunning: Bool { lock.withLock { status == nil } }

    /// The exit code, or 128 + the signal that ended the process.
    package var exitStatus: Int32 {
        let raw = lock.withLock { status } ?? -1
        let signal = raw & 0x7f
        return signal == 0 ? (raw >> 8) & 0xff : 128 + signal
    }

    package func wait(timeout: TimeInterval) -> Bool {
        exited.wait(timeout: .now() + timeout) == .success
    }

    /// Up to `timeout` for the process to exit; past it, its whole group is
    /// stopped. Returns whether it exited by itself.
    package func waitOrTerminateGroup(timeout: TimeInterval) -> Bool {
        guard wait(timeout: timeout) else {
            terminateGroup()
            return false
        }
        return true
    }

    /// SIGINT to the group (go cancels its child processes on an
    /// interrupt), up to `grace` for the leader to exit, then SIGKILL to
    /// whatever is left of the group, and the leader reaped. A process that
    /// already exited is left alone: its group id may be reused.
    package func terminateGroup(grace: TimeInterval = 10) {
        guard isRunning else { return }
        _ = killpg(pid, SIGINT)
        _ = wait(timeout: grace)
        _ = killpg(pid, SIGKILL)
        exited.wait()
    }

    /// Spawns `executable args` in `cwd` as a new group leader, with stdin
    /// on /dev/null and stdout and stderr in the given files, default signal
    /// dispositions and only fds 0–2 inherited.
    package static func spawn(
        _ executable: URL, _ args: [String], cwd: URL, env: [String: String], stdout: URL, stderr: URL
    ) throws -> GroupProcess {
        var actions: posix_spawn_file_actions_t?
        guard posix_spawn_file_actions_init(&actions) == 0 else { throw spawnError(errno) }
        defer { posix_spawn_file_actions_destroy(&actions) }
        posix_spawn_file_actions_addopen(&actions, 0, "/dev/null", O_RDONLY, 0)
        posix_spawn_file_actions_addopen(&actions, 1, stdout.path, O_WRONLY | O_CREAT | O_TRUNC, 0o600)
        posix_spawn_file_actions_addopen(&actions, 2, stderr.path, O_WRONLY | O_CREAT | O_TRUNC, 0o600)
        posix_spawn_file_actions_addchdir_np(&actions, cwd.path)

        var attributes: posix_spawnattr_t?
        guard posix_spawnattr_init(&attributes) == 0 else { throw spawnError(errno) }
        defer { posix_spawnattr_destroy(&attributes) }
        posix_spawnattr_setflags(
            &attributes, Int16(POSIX_SPAWN_SETPGROUP | POSIX_SPAWN_SETSIGDEF | POSIX_SPAWN_SETSIGMASK | POSIX_SPAWN_CLOEXEC_DEFAULT))
        posix_spawnattr_setpgroup(&attributes, 0)
        var none = sigset_t()
        sigemptyset(&none)
        posix_spawnattr_setsigmask(&attributes, &none)
        var all = sigset_t()
        sigfillset(&all)
        posix_spawnattr_setsigdefault(&attributes, &all)

        let argv = ([executable.path] + args).map { strdup($0) } + [nil]
        let envp = env.map { strdup("\($0.key)=\($0.value)") } + [nil]
        defer {
            argv.forEach { free($0) }
            envp.forEach { free($0) }
        }
        var pid: pid_t = 0
        let rc = posix_spawn(&pid, executable.path, &actions, &attributes, argv, envp)
        guard rc == 0 else { throw spawnError(rc) }
        return GroupProcess(pid: pid)
    }

    private static func spawnError(_ code: Int32) -> Error {
        GoInteropHelper.Failure("posix_spawn failed: \(String(cString: strerror(code)))")
    }
}

/// The groups still running, for tearDown to reap.
package final class LiveGroups: @unchecked Sendable {
    private let lock = NSLock()
    private var groups: [ObjectIdentifier: GroupProcess] = [:]

    package func add(_ process: GroupProcess) { lock.withLock { groups[ObjectIdentifier(process)] = process } }
    package func remove(_ process: GroupProcess) { lock.withLock { _ = groups.removeValue(forKey: ObjectIdentifier(process)) } }

    package func reapAll() {
        let running = lock.withLock { Array(groups.values) }
        running.forEach { $0.terminateGroup() }
    }
}
