import XCTest
@testable import WatchtowerDesktop

/// The wire shapes both sides agree on, pinned by Go's fixtures.
final class BrowserWireGoldenTests: XCTestCase {
    private var fixtures: URL {
        URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .appendingPathComponent("internal/browserwire/testdata")
    }

    func testDecodesGoFixtures() throws {
        let files = try FileManager.default.contentsOfDirectory(at: fixtures, includingPropertiesForKeys: nil)
            .filter { $0.pathExtension == "jsonl" }
        XCTAssertGreaterThanOrEqual(files.count, 5)
        for file in files {
            let data = try Data(contentsOf: file)
            for line in data.split(separator: UInt8(ascii: "\n")) {
                XCTAssertEqual(
                    text(try reencoded(Data(line), name: file.lastPathComponent)),
                    text(Data(line)).map { $0 + "\n" }, file.lastPathComponent
                )
            }
        }
    }

    private func text(_ data: Data) -> String? { String(data: data, encoding: .utf8) }

    private func reencoded(_ line: Data, name: String) throws -> Data {
        func again<T: Codable>(_ type: T.Type) throws -> Data { try BrowserWire.line(BrowserWire.decode(type, from: line)) }
        if name.hasPrefix("hello_reply") { return try again(BrowserWire.HelloReply.self) }
        if name.hasPrefix("hello") { return try again(BrowserWire.Hello.self) }
        if name.hasPrefix("request") { return try again(BrowserWire.Request.self) }
        if name.hasPrefix("response") { return try again(BrowserWire.Response.self) }
        XCTFail("a fixture of an unknown kind: \(name)")
        return line
    }

    func testFixtureValues() throws {
        let hello = try BrowserWire.decode(BrowserWire.Hello.self, from: Data(contentsOf: fixtures.appending(path: "hello.jsonl")))
        XCTAssertEqual(hello, .init(cwd: "/w/app", key: "session:42", pid: 4242, v: BrowserWire.version))
        let refused = try BrowserWire.decode(
            BrowserWire.Response.self, from: Data(contentsOf: fixtures.appending(path: "response_error.jsonl"))
        )
        XCTAssertEqual(refused, .failure(2, .init(.outsideGrant, "example.net is outside the grant")))
        XCTAssertNil(refused.error?.notRun)
        let late = try BrowserWire.decode(
            BrowserWire.Response.self, from: Data(contentsOf: fixtures.appending(path: "response_not_run.jsonl"))
        )
        XCTAssertEqual(late.error?.notRun, true)
    }

    /// Only a connect run's hello has a token: no other says the word at all.
    func testOnlyAConnectHelloHasAToken() throws {
        let hello = try BrowserWire.decode(
            BrowserWire.Hello.self, from: Data(contentsOf: fixtures.appending(path: "hello_connect.jsonl"))
        )
        XCTAssertEqual(hello, .init(cwd: "/w/app", key: "connect:7", pid: 4242, token: "tok-ZZ", v: BrowserWire.version))
        for key in ["session:42", "chat:3"] {
            let line = try XCTUnwrap(text(try BrowserWire.line(BrowserWire.Hello(cwd: "/w/app", key: key, pid: 1, v: 2))))
            XCTAssertFalse(line.contains("token"), line)
        }
    }

    /// The owner's time to answer an eval question, as Go has it too.
    func testEvalWaitIsTheFixtures() throws {
        struct Waits: Decodable {
            let evalWaitSeconds: Int
            enum CodingKeys: String, CodingKey { case evalWaitSeconds = "eval_wait_seconds" }
        }
        let waits = try JSONDecoder().decode(Waits.self, from: Data(contentsOf: fixtures.appending(path: "waits.json")))
        XCTAssertEqual(waits.evalWaitSeconds, 90)
        XCTAssertEqual(BrowserWire.evalWait, .seconds(waits.evalWaitSeconds))
    }

    /// How long a connect run waits for the owner's wheel, as Go has it too.
    func testConnectWheelWaitIsTheFixtures() throws {
        struct Waits: Decodable {
            let connectWheelWaitSeconds: Int
            enum CodingKeys: String, CodingKey { case connectWheelWaitSeconds = "connect_wheel_wait_seconds" }
        }
        let waits = try JSONDecoder().decode(Waits.self, from: Data(contentsOf: fixtures.appending(path: "waits.json")))
        XCTAssertEqual(waits.connectWheelWaitSeconds, 10)
        XCTAssertEqual(BrowserCommands.connectWheelWait, .seconds(waits.connectWheelWaitSeconds))
    }

    /// The Go client takes a success without a result for an error, and
    /// arguments are always written.
    func testEmptyResultAndArgumentsAreWritten() throws {
        XCTAssertEqual(text(try BrowserWire.line(BrowserWire.Response.success(3))), #"{"id":3,"result":{}}"# + "\n")
        XCTAssertEqual(
            text(try BrowserWire.line(BrowserWire.Request(cmd: "status", id: 1))),
            #"{"args":null,"cmd":"status","id":1}"# + "\n"
        )
        let bare = try BrowserWire.decode(BrowserWire.Request.self, from: Data(#"{"cmd":"status","id":1}"#.utf8))
        XCTAssertEqual(bare.args, .null)
    }

    func testKeys() {
        XCTAssertEqual(BrowserKey(wire: "session:7"), .session(7))
        XCTAssertEqual(BrowserKey(wire: "chat:12"), .chat(12))
        XCTAssertEqual(BrowserKey(wire: "connect:7"), .connect(7))
        for key in [BrowserKey.session(7), .chat(12), .connect(7)] { XCTAssertEqual(BrowserKey(wire: key.wire), key) }
        for bad in ["", "session", "session:", "session:0", "session:-1", "session:+1", "session:01", "session:1:2", "tab:1", "chat: 1",
                    "connect:0", "connect:01", "connect:", "Connect:1", "connect:9007199254740992"] {
            XCTAssertNil(BrowserKey(wire: bad), bad)
        }
    }
}
