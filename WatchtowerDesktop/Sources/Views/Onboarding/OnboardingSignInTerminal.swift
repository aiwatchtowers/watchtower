import AppKit
import SwiftTerm
import SwiftUI

/// The Goals step's embedded sign-in (or update) terminal: one command in a
/// PTY, in the onboarding window. Not a Workbench session — no session
/// host, nothing stored.
///
/// The process group: SwiftTerm starts the shell with `forkpty`, whose
/// child runs `login_tty` → `setsid`, so the shell leads a new session and
/// a new process group whose id is its pid. A non-interactive `zsh -c`
/// runs without job control, so everything the command spawns (an update's
/// `npm`/`brew` children, a background job) stays in that group, and
/// `stop()` reaches all of it with one `killpg`.
///
/// One session runs one command: a second `start` is ignored. SwiftTerm's
/// `LocalProcess` refuses a start while the previous run winds down, so the
/// Goals step makes a fresh session for every run.
@MainActor
final class OnboardingSignInSession {
    private let environment: [String: String]
    private let onExit: (Int32?) -> Void
    private let shell: String
    private let terminal: PalettedTerminalView
    /// The process's delegate, held weakly by it.
    private let delegateBox: ProcessDelegate
    /// The shell in its PTY; its output and exit arrive on the main queue.
    let process: LocalProcess
    private(set) var isRunning = false
    /// The running shell's pid (= its process group id), 0 when none.
    /// `nonisolated(unsafe)`: touched on the main actor and by deinit,
    /// which runs when nothing else holds the session.
    nonisolated(unsafe) private var pid: pid_t = 0
    /// Set by the first `start`; every later `start` is a no-op.
    private var started = false
    /// Bumped when the run stops or finishes: an exit that arrives after
    /// that is dropped, so `onExit` fires at most once.
    private var generation = 0

    /// `shell` is a test seam; the app always runs the login zsh.
    init(environment: [String: String], onExit: @escaping (Int32?) -> Void, shell: String = "/bin/zsh") {
        self.environment = environment
        self.onExit = onExit
        self.shell = shell
        terminal = PalettedTerminalView(frame: NSRect(x: 0, y: 0, width: 640, height: 200))
        delegateBox = ProcessDelegate()
        process = LocalProcess(delegate: delegateBox, dispatchQueue: .main)
        delegateBox.session = self
        terminal.hostInput = { [process] bytes, _ in process.send(data: bytes[...]) }
        terminal.hostResize = { [weak self] _, _ in
            guard let self else { return }
            var size = windowSize
            _ = process.updateWindowSize(&size)
        }
    }

    deinit {
        Self.killGroup(pid)
    }

    var view: TerminalView { terminal }

    fileprivate var windowSize: winsize {
        let grid = terminal.terminalDimensions
        return winsize(ws_row: UInt16(grid.rows), ws_col: UInt16(grid.cols), ws_xpixel: 0, ws_ypixel: 0)
    }

    fileprivate func feed(_ bytes: ArraySlice<UInt8>) {
        terminal.feed(byteArray: bytes)
    }

    /// Runs `<shell> -lc <command>` in the terminal, once per session: a
    /// second call (running or finished) does nothing. A start that cannot
    /// fork reports `onExit(127)`, as a shell that cannot exec does.
    func start(command: String) {
        guard !started else { return }
        started = true
        let run = generation
        var env = environment
        if env["TERM"] == nil { env["TERM"] = "xterm-256color" }
        let launch = process.startProcessChecked(
            executable: shell,
            args: ["-lc", command],
            environment: env.map { "\($0.key)=\($0.value)" }
        )
        guard case .success = launch else {
            Task { @MainActor [weak self] in self?.finish(run: run, code: 127) }
            return
        }
        isRunning = true
        // Already 0 when the shell is gone by now: its exit is on the way.
        pid = process.shellPid
    }

    /// SIGTERM to the whole group, SIGKILL to what is left a second later;
    /// SwiftTerm reaps the shell. `onExit` is not called.
    func stop() {
        guard isRunning else { return }
        generation += 1
        isRunning = false
        let group = pid
        pid = 0
        // SwiftTerm's SIGTERM reaches the shell only, ours the group.
        process.terminate()
        Self.killGroup(group)
    }

    nonisolated private static func killGroup(_ group: pid_t) {
        guard group > 0 else { return }
        _ = killpg(group, SIGTERM)
        // A group id is not reused while the group has members, and pids do
        // not wrap within a second: this reaches stragglers or no one.
        DispatchQueue.global().asyncAfter(deadline: .now() + 1) {
            _ = killpg(group, SIGKILL)
        }
    }

    /// SwiftTerm reaped the shell. `nil` = a signal killed it, or its status
    /// was lost; SwiftTerm does not say which: a failure without a number.
    fileprivate func processTerminated(exitCode: Int32?) {
        guard isRunning else { return }
        isRunning = false
        pid = 0
        finish(run: generation, code: exitCode)
    }

    private func finish(run: Int, code: Int32?) {
        guard run == generation else { return }
        generation += 1
        onExit(code)
    }
}

/// SwiftTerm's process delegate; every call comes on the main queue.
private final class ProcessDelegate: LocalProcessDelegate {
    weak var session: OnboardingSignInSession?

    func processTerminated(_ source: LocalProcess, exitCode: Int32?) {
        MainActor.assumeIsolated { session?.processTerminated(exitCode: exitCode) }
    }

    func dataReceived(slice: ArraySlice<UInt8>) {
        MainActor.assumeIsolated { session?.feed(slice) }
    }

    func getWindowSize() -> winsize {
        MainActor.assumeIsolated { session?.windowSize ?? winsize(ws_row: 25, ws_col: 80, ws_xpixel: 0, ws_ypixel: 0) }
    }
}

/// The session's terminal view in SwiftUI.
struct OnboardingSignInTerminal: NSViewRepresentable {
    let session: OnboardingSignInSession

    func makeNSView(context: Context) -> TerminalView {
        session.view
    }

    func updateNSView(_ nsView: TerminalView, context: Context) {}
}
