import AppKit
import XCTest
@testable import WatchtowerDesktop

/// What a command answered, as a test reads it.
struct CommandAnswer {
    let response: BrowserWire.Response

    var error: BrowserWire.Failure? { response.error }

    subscript(_ field: String) -> BrowserWire.JSON? {
        guard case let .object(fields) = response.result else { return nil }
        return fields[field]
    }

    func text(_ field: String) -> String {
        guard case let .string(text) = self[field] else { return "" }
        return text
    }

    func number(_ field: String) -> Int? {
        guard case let .int(number) = self[field] else { return nil }
        return Int(number)
    }

    /// The dialogs of the page, each as `kind: text`.
    var dialogs: [String] {
        struct Dialog: Decodable {
            let kind: String
            let text: String
        }
        return ((try? self["dialogs"]?.decoded(as: [Dialog].self)) ?? []).map { "\($0.kind): \($0.text)" }
    }

    /// The hosts outside the grant the page takes its styles and scripts from.
    var blocked: [String] { (try? self["blocked"]?.decoded(as: [String].self)) ?? [] }

    /// The whole answer: what an agent could read of it.
    var line: String { (try? BrowserWire.line(response)).flatMap { String(data: $0, encoding: .utf8) } ?? "" }
}

extension BoundaryFixture {
    /// Sends a command as the CLI does and waits a little longer than its budget.
    func command(_ cmd: String, _ args: [String: Any] = [:], id: Int64 = 1) async throws -> CommandAnswer {
        CommandAnswer(response: try await client.call(cmd, args: Self.json(args), id: id, within: 40))
    }

    static func json(_ args: [String: Any]) throws -> String {
        try XCTUnwrap(String(data: JSONSerialization.data(withJSONObject: args), encoding: .utf8))
    }

    /// A page of `Fixtures/`.
    static func page(_ name: String) throws -> String {
        let file = URL(fileURLWithPath: #filePath).deletingLastPathComponent().appendingPathComponent("Fixtures/\(name).html")
        return try String(contentsOf: file, encoding: .utf8)
    }

    /// Serves a page of `Fixtures/` and has the agent open it.
    @discardableResult
    func open(_ name: String, line: UInt = #line) async throws -> CommandAnswer {
        proxy.serve("\(Self.allowed)/\(name)", .init(body: try Self.page(name)))
        return try await openPath("/\(name)", line: line)
    }

    /// The same with a page given as text.
    @discardableResult
    func open(html: String, at path: String = "/page", line: UInt = #line) async throws -> CommandAnswer {
        proxy.serve(Self.allowed + path, .html(html))
        return try await openPath(path, line: line)
    }

    private func openPath(_ path: String, line: UInt) async throws -> CommandAnswer {
        let answer = try await command("open", ["url": "http://\(Self.allowed)\(path)"])
        XCTAssertNil(answer.error, line: line)
        return answer
    }

    func read(_ mode: String = "outline", _ more: [String: Any] = [:], line: UInt = #line) async throws -> String {
        let answer = try await command("read", more.merging(["mode": mode]) { $1 })
        XCTAssertNil(answer.error, line: line)
        return answer.text("text")
    }

    func act(_ ref: String, _ action: String = "click", _ text: String? = nil) async throws -> CommandAnswer {
        var args = ["ref": ref, "action": action]
        args["text"] = text
        return try await command("act", args)
    }

    /// A new browser whose look for blocked hosts does `first` and then never ends.
    func holdLook(_ first: String) async throws {
        let (begin, resource) = ("const sources = () => {", BrowserScripts.resource)
        defer { BrowserScripts.resource = resource }
        XCTAssertTrue(try XCTUnwrap(resource("BrowserOutline")).contains(begin))
        BrowserScripts.resource = {
            resource($0)?.replacingOccurrences(
                of: begin, with: "const sources = async () => { \(first); await new Promise(done => { globalThis.heldLook = done; });"
            )
        }
        try await install([Self.allowed])
    }

    /// An eval that runs `first`, then waits in the page until `endScript`.
    func waitingScript(_ first: String = "", line: UInt = #line) async -> Task<CommandAnswer, Error> {
        if view.title == "started" {
            // Left by the one before.
            try? await run("document.title = ''")
            await eventually("the title is fresh", line: line) { view.title != "started" }
        }
        let call = Task {
            try await command("eval", ["js": """
                \(first)
                document.title = 'started';
                await new Promise(done => addEventListener('go', done, { once: true }));
                return 7
                """])
        }
        await eventually("the script runs", line: line) { view.title == "started" }
        return call
    }

    func endScript() async throws { try await run("dispatchEvent(new Event('go'))") }

    /// Sends a command over a connection of its own, behind those that run.
    func behind(_ cmd: String, _ args: [String: Any]) async throws -> Task<CommandAnswer, Error> {
        let client = try await space.client()
        _ = try await client.ensure()
        let json = try Self.json(args)
        let before = instance.waitingCalls
        let call = Task { CommandAnswer(response: try await client.call(cmd, args: json, within: 40)) }
        await eventually("the \(cmd) waits") { instance.waitingCalls == before + 1 }
        return call
    }

    var grantFolder: String { instance.grant?.folder ?? "" }

    func files() -> [String] { ((try? FileManager.default.contentsOfDirectory(atPath: grantFolder)) ?? []).sorted() }
}
