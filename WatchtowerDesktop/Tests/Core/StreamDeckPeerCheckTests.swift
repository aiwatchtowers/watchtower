import Foundation
import Security
import XCTest
@testable import WatchtowerCore

/// Who may read the deck's signing key: the signed Node the Stream Deck software runs our plugin with, and
/// nobody else (#3908).
final class StreamDeckPeerCheckTests: XCTestCase {
    /// Stored answers, and which of them were asked for.
    private final class FakePeer: StreamDeckPeerReading {
        var node: Bool? = true // swiftlint:disable:this discouraged_optional_boolean
        var streamDeck: Bool? = true // swiftlint:disable:this discouraged_optional_boolean
        var args: [String]? = [StreamDeckPeerCheckTests.script]
        /// What happens to the process once its arguments are read.
        var afterArguments: (FakePeer) -> Void = { _ in }
        private(set) var asked: [String] = []

        func peerSatisfies(_ requirement: String) -> Bool? { // swiftlint:disable:this discouraged_optional_boolean
            asked.append("peer: \(requirement)")
            return node
        }

        func parentSatisfies(_ requirement: String) -> Bool? { // swiftlint:disable:this discouraged_optional_boolean
            asked.append("parent: \(requirement)")
            return streamDeck
        }

        func arguments() -> [String]? {
            asked.append("arguments")
            defer { afterArguments(self) }
            return args
        }
    }

    private static let home = "/tmp/home"
    private static let script = home
        + "/Library/Application Support/com.elgato.StreamDeck/Plugins/com.watchtower.deck.sdPlugin/bin/plugin.js"

    private var fds: [Int32] = []

    override func tearDown() {
        fds.forEach { close($0) }
        fds = []
    }

    private func refusal(_ change: (FakePeer) -> Void) -> StreamDeckPeerRefusal? {
        let peer = FakePeer()
        change(peer)
        return StreamDeckPeerCheck.refusal(of: peer, home: Self.home)
    }

    // MARK: - The three checks

    func testAllThreeChecksPassGivesTheKey() {
        let peer = FakePeer()
        XCTAssertNil(StreamDeckPeerCheck.refusal(of: peer, home: Self.home))
        XCTAssertEqual(peer.asked, [
            "peer: \(StreamDeckPeerCheck.nodeRequirement)",
            "parent: \(StreamDeckPeerCheck.streamDeckRequirement)",
            "arguments",
            "peer: \(StreamDeckPeerCheck.nodeRequirement)"
        ])
    }

    /// The parent and the arguments are read by pid. When the peer is gone after that, they may be another process's.
    func testAPeerWhoseTokenNoLongerHoldsAfterThePidReadsIsRefused() {
        XCTAssertEqual(refusal { $0.afterArguments = { $0.node = nil } }, .unreadable)
        XCTAssertEqual(refusal { $0.afterArguments = { $0.node = false } }, .unreadable)
        XCTAssertNil(refusal { $0.afterArguments = { $0.node = true } })
    }

    func testAnotherScriptStaysTheReasonWhenThePeerIsGoneAfterwards() {
        XCTAssertEqual(refusal {
            $0.args = []
            $0.afterArguments = { $0.node = nil }
        }, .notPlugin)
    }

    func testAPeerThatIsNotNodeIsRefused() {
        let peer = FakePeer()
        peer.node = false
        XCTAssertEqual(StreamDeckPeerCheck.refusal(of: peer, home: Self.home), .notNode)
        XCTAssertEqual(peer.asked, ["peer: \(StreamDeckPeerCheck.nodeRequirement)"])
    }

    func testAParentThatIsNotStreamDeckIsRefused() {
        XCTAssertEqual(refusal { $0.streamDeck = false }, .notStreamDeck)
    }

    func testAnotherScriptIsRefused() {
        XCTAssertEqual(refusal { $0.args = ["/tmp/home/other.js"] }, .notPlugin)
        XCTAssertEqual(refusal { $0.args = ["--enable-source-maps"] }, .notPlugin)
        XCTAssertEqual(refusal { $0.args = [] }, .notPlugin)
    }

    func testAnArgumentBeforeTheScriptThatIsNotAnOptionIsRefused() {
        XCTAssertEqual(refusal { $0.args = ["other.js", Self.script] }, .notPlugin)
    }

    func testOptionsBeforeTheScriptAreSkipped() {
        XCTAssertNil(refusal {
            $0.args = ["--no-global-search-paths", "--enable-source-maps", Self.script, "-port", "1"]
        })
    }

    func testAProcessThatCannotBeReadIsUnreadable() {
        XCTAssertEqual(refusal { $0.node = nil }, .unreadable)
        XCTAssertEqual(refusal { $0.streamDeck = nil }, .unreadable)
        XCTAssertEqual(refusal { $0.args = nil }, .unreadable)
    }

    func testTheRequirementsNameTheTeams() {
        for text in [StreamDeckPeerCheck.nodeRequirement, StreamDeckPeerCheck.streamDeckRequirement] {
            var requirement: SecRequirement?
            XCTAssertEqual(SecRequirementCreateWithString(text as CFString, [], &requirement), errSecSuccess, text)
            XCTAssertTrue(text.contains("Y93VXCB8Q5"), text)
        }
        XCTAssertTrue(StreamDeckPeerCheck.nodeRequirement.contains("HX7739G8FX"))
    }

    // MARK: - The live reader, over a socket this process holds both ends of

    private func livePeer() throws -> LiveStreamDeckPeer {
        try XCTUnwrap(LiveStreamDeckPeer(socket: socketPair()))
    }

    private func socketPair() throws -> Int32 {
        var ends: [Int32] = [0, 0]
        XCTAssertEqual(socketpair(AF_UNIX, SOCK_STREAM, 0, &ends), 0, "errno \(errno)")
        fds += ends
        return ends[0]
    }

    /// The designated requirement of `code`'s signature, as text.
    private func ownRequirement(of code: SecCode) throws -> String {
        var staticCode: SecStaticCode?
        XCTAssertEqual(SecCodeCopyStaticCode(code, [], &staticCode), errSecSuccess)
        var requirement: SecRequirement?
        XCTAssertEqual(
            SecCodeCopyDesignatedRequirement(try XCTUnwrap(staticCode), [], &requirement), errSecSuccess
        )
        var text: CFString?
        XCTAssertEqual(SecRequirementCopyString(try XCTUnwrap(requirement), [], &text), errSecSuccess)
        return try XCTUnwrap(text) as String
    }

    private func thisProcesssRequirement() throws -> String {
        var code: SecCode?
        XCTAssertEqual(SecCodeCopySelf([], &code), errSecSuccess)
        return try ownRequirement(of: XCTUnwrap(code))
    }

    func testTheLiveCheckRefusesThisTestProcess() throws {
        XCTAssertEqual(StreamDeckPeerCheck.live(try socketPair()), .notNode)
    }

    func testADescriptorWithoutAnAuditTokenIsUnreadable() {
        XCTAssertNil(LiveStreamDeckPeer(socket: -1))
        XCTAssertEqual(StreamDeckPeerCheck.live(-1), .unreadable)
    }

    func testTheLiveReaderNamesThisProcess() throws {
        XCTAssertEqual(try livePeer().pid, getpid())
    }

    func testTheLiveReaderPassesThisProcesssOwnRequirement() throws {
        let peer = try livePeer()
        XCTAssertEqual(peer.peerSatisfies(try thisProcesssRequirement()), true)
        XCTAssertEqual(peer.peerSatisfies(#"identifier "no.such.program""#), false)
        XCTAssertNil(peer.peerSatisfies("this is not a requirement"))
    }

    func testTheLiveReaderReadsThisProcesssArguments() throws {
        XCTAssertEqual(try livePeer().arguments(), Array(CommandLine.arguments.dropFirst()))
    }

    func testTheLiveReaderFindsTheParent() throws {
        let peer = try livePeer()
        XCTAssertEqual(peer.parentPID(), getppid())
        let parent = try XCTUnwrap(LiveStreamDeckPeer(pid: getppid()).code())
        XCTAssertEqual(peer.parentSatisfies(try ownRequirement(of: parent)), true)
        XCTAssertEqual(peer.parentSatisfies(#"identifier "no.such.program""#), false)
    }

    func testTheReaderByPidAgreesWithTheReaderBySocket() throws {
        let bySocket = try livePeer()
        let byPid = LiveStreamDeckPeer(pid: getpid())
        let requirement = try thisProcesssRequirement()
        XCTAssertEqual(byPid.pid, bySocket.pid)
        XCTAssertEqual(byPid.peerSatisfies(requirement), true)
        XCTAssertEqual(byPid.parentPID(), bySocket.parentPID())
        XCTAssertEqual(byPid.arguments(), Array(CommandLine.arguments.dropFirst()))
    }

    /// Run by hand against the plugin process on a Mac with a deck: `WT_DECK_PLUGIN_PID=<pid>`.
    func testTheRunningPluginPassesTheChecks() throws {
        guard let text = ProcessInfo.processInfo.environment["WT_DECK_PLUGIN_PID"] else {
            throw XCTSkip("WT_DECK_PLUGIN_PID is not set")
        }
        let pid = try XCTUnwrap(pid_t(text), "WT_DECK_PLUGIN_PID is not a number")
        guard pid > 0, kill(pid, 0) == 0 else { return XCTFail("WT_DECK_PLUGIN_PID names no process of this user") }
        XCTAssertNil(StreamDeckPeerCheck.refusal(of: LiveStreamDeckPeer(pid: pid), home: NSHomeDirectory()))
    }
}
