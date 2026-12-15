import XCTest
import WatchtowerTestSupport

/// HARNESS-03 — a harness's name lives only in its own module (spec
/// 2026-12-13-harness-modules-design.md, "The strict name guard (D4)"). The
/// Swift twin of `TestHARNESS03_NamesStayInModules` in `internal/harness`:
/// it scans every non-test Swift source of the Desktop, the Kit, the chat
/// packages, the interface package and the iPhone app (generated files
/// aside) for a string literal equal to a registered id, label, tag,
/// display, product or wire name (any case) and for an identifier with a
/// registered id as one of its words (`codexHome`, `.claude`,
/// `claudePath`). The names come from the generated `AgentFixtures`, never a
/// list of their own. It flags everything `LLMTransportGuardTests` flags
/// (`testHARNESS03CoversLLMTRANSPORT01`).
///
/// Phase 0 runs it against `Fixtures/harness_allow_swift.txt`, today's hits
/// keyed by file and token (no line numbers): the list only shrinks, a
/// stale line fails, and the last phase-0 task deletes the file.
final class HarnessNameGuardTests: XCTestCase {
    /// The sum of the baseline's counts. It may only be lowered: an added
    /// line or a raised count fails even when the hits match.
    private static let baselineCeiling = 409

    /// BEHAVIOR HARNESS-03 — see docs/inventory/harness.md
    func testHARNESS03NamesStayInModules() throws {
        let hits = try Self.repoHits()
        let base = try Self.readBaseline()
        for key in hits.keys.sorted() {
            let count = hits[key] ?? 0
            let allowed = base[key]?.count ?? 0
            XCTAssertLessThanOrEqual(
                count, allowed,
                "\(key) | \(count): \(count) harness name(s), baseline allows \(allowed). Read the name from the "
                    + "registry (AgentRow) or move the code into the harness's Go module; the baseline only "
                    + "shrinks (HARNESS-03)"
            )
        }
    }

    /// BEHAVIOR HARNESS-03 — see docs/inventory/harness.md
    func testHARNESS03BaselineOnlyShrinks() throws {
        let hits = try Self.repoHits()
        let base = try Self.readBaseline()
        let total = base.values.reduce(0) { $0 + $1.count }
        XCTAssertLessThanOrEqual(
            total, Self.baselineCeiling,
            "harness_allow_swift.txt allows \(total) hits in all, over the ceiling \(Self.baselineCeiling): "
                + "the baseline only shrinks — never add a line or raise a count (HARNESS-03)"
        )
        XCTAssertGreaterThanOrEqual(
            total, Self.baselineCeiling,
            "harness_allow_swift.txt allows \(total) hits in all, under the ceiling \(Self.baselineCeiling): "
                + "lower baselineCeiling to \(total)"
        )
        for key in base.keys.sorted() {
            let entry = base[key] ?? BaselineEntry(count: 0, line: 0)
            let remaining = hits[key] ?? 0
            XCTAssertGreaterThanOrEqual(
                remaining, entry.count,
                "\(key) (line \(entry.line)) allows \(entry.count) hit(s) but \(remaining) remain: "
                    + "lower the count or delete the line, the baseline only shrinks"
            )
        }
    }

    /// Every LLMTRANSPORT-01 hit in the repository is a HARNESS-03 hit too:
    /// its literal as a literal, its enum case as an identifier.
    func testHARNESS03CoversLLMTRANSPORT01() throws {
        Self.assertCovers(old: try LLMTransportGuardTests.repoHits(), new: try Self.repoHits())
    }

    func testHARNESS03CatchesEveryForm() {
        let source = """
        // if provider == "claude" { } is a comment, not a name
        /* codexHome in a block /* nested */ comment
           is not a name either */
        let help = \"\"\"
            claude in a multi-line text is no literal equal to a name
            \"\"\"
        struct Paths {
            var codexHome: String
            var claudeai: String
            var encodex = "claude is here"
            var sampleAgentRoot = ""
        }
        func pick(provider: String, kind: AgentKind) -> Bool {
            if provider == "codex" { useTools() }
            guard "OLLAMA" != name else { return false }
            if kind == .claude || kind != AgentKind.codex { }
            let title = "Codex CLI"
            let label = #"claude-code"#
            let shown = "Ollama / Local"
            let path = "\\(claudePath)/bin"
            let wire = "claude_code"
            let known = ["claude", "openai"].contains(provider)
            let agent2 = 1, agent22 = 2
            return kind == .codexCLI
        }
        """
        var names = Self.names()
        names.addID("sample-agent")
        names.addID("agent2")
        let got = Self.hits(in: source, file: "X.swift", names: names)
        let want: [String: Int] = [
            "X.swift | ident codexHome": 1,
            "X.swift | ident sampleAgentRoot": 1,
            #"X.swift | literal "codex""#: 1,
            #"X.swift | literal "OLLAMA""#: 1,
            "X.swift | ident claude": 1,
            "X.swift | ident codex": 1,
            #"X.swift | literal "Codex CLI""#: 1,
            #"X.swift | literal "claude-code""#: 1,
            #"X.swift | literal "Ollama / Local""#: 1,
            "X.swift | ident claudePath": 1,
            #"X.swift | literal "claude_code""#: 1,
            #"X.swift | literal "claude""#: 1,
            "X.swift | ident agent2": 1,
            "X.swift | ident codexCLI": 1
        ]
        XCTAssertEqual(got, want)
    }

    /// A neutral source — a name only inside a longer word, a longer text,
    /// a comment or an interpolated literal — has no hit.
    func testHARNESS03NeutralSourceHasNoHit() {
        let source = """
        // claude, codex and ollama in a comment
        let encodexed = "a claude session"
        let claudeai = "\\(name)claude"
        let url = "https://example.com" // == "claude" after a URL is a comment
        """
        XCTAssertEqual(Self.hits(in: source, file: "X.swift", names: Self.names()), [:])
    }

    /// The scanner flags every form `LLMTransportGuardTests` flags: its own
    /// self-test's kinds of checks, run through both scanners.
    func testHARNESS03CatchesEveryLLMTRANSPORTForm() {
        let source = """
        func pick(provider: String, kind: AgentKind) {
            if provider == "codex" { useTools() }
            guard "ollama" != name else { return }
            if kind == .claude || kind != AgentKind.codex { }
            switch provider {
            case .ollama, .codex: break
            case "claude": break
            default: break
            }
            if case .codex = kind { }
            let known = ["claude", "openai"].contains (provider)
            let one = { switch kind { case .ollama: 1; default: 0 } }
        }
        var isCodex: Bool {
            kind == .codexCLI || kind == .claudeCode
        }
        """
        let old = LLMTransportGuardTests.hits(in: source, file: "X.swift")
        XCTAssertFalse(old.isEmpty)
        Self.assertCovers(old: old, new: Self.hits(in: source, file: "X.swift", names: Self.names()))
    }

    func testHARNESS03IdentWords() {
        let cases: [String: [String]] = [
            "codexHome": ["codex", "home"],
            "ClaudeFailure": ["claude", "failure"],
            "CODEX_HOME": ["codex", "home"],
            "newHTTPCodex2Run": ["new", "http", "codex", "2", "run"],
            "claudeai": ["claudeai"],
            "_": []
        ]
        for (input, want) in cases {
            XCTAssertEqual(Self.identWords(input), want, input)
        }
    }

    // MARK: - Names

    /// What the scanner looks for, read from the generated fixture.
    struct NameSet {
        /// Each id's words (`sample-agent` → sample, agent), matched as a
        /// run of an identifier's words.
        var ids: [[String]] = []
        /// Lower-case ids and names, matched as whole literals.
        var literals: Set<String> = []

        mutating func addID(_ id: String) {
            ids.append(HarnessNameGuardTests.identWords(id.replacingOccurrences(of: "-", with: "_")))
            literals.insert(id.lowercased())
        }

        func matchesIdentifier(_ name: String) -> Bool {
            let words = HarnessNameGuardTests.identWords(name)
            return ids.contains { id in
                !id.isEmpty && words.count >= id.count
                    && (0...(words.count - id.count)).contains { Array(words[$0..<$0 + id.count]) == id }
            }
        }
    }

    static func names() -> NameSet {
        var out = NameSet()
        for row in AgentFixtures.rows {
            out.addID(row.id)
            for name in [row.label, row.tag, row.displayName, row.productName, row.wireAgent] where !name.isEmpty {
                out.literals.insert(name.lowercased())
            }
        }
        XCTAssertFalse(out.ids.isEmpty, "no harness is registered: the guard would scan for nothing")
        return out
    }

    /// Splits an identifier into lower-case words at underscores, case
    /// changes (an acronym run ends before its last capital when a lower
    /// case letter follows) and digit runs — Go's `identWords`.
    static func identWords(_ name: String) -> [String] {
        var words: [String] = []
        var cur: [Character] = []
        func flush() {
            if !cur.isEmpty { words.append(String(cur).lowercased()) }
            cur = []
        }
        let chars = Array(name)
        for (index, char) in chars.enumerated() {
            if char == "_" {
                flush()
                continue
            }
            if let prev = cur.last {
                if char.isNumber {
                    if !prev.isNumber { flush() }
                } else if char.isUppercase {
                    let nextLower = index + 1 < chars.count && chars[index + 1].isLowercase
                    if !prev.isUppercase || nextLower { flush() }
                } else if prev.isNumber {
                    flush()
                }
            }
            cur.append(char)
        }
        flush()
        return words
    }

    // MARK: - Scanner

    /// Returns "<file> | literal "<text>"" and "<file> | ident <name>" →
    /// count for one source file.
    static func hits(in source: String, file: String, names: NameSet) -> [String: Int] {
        var out: [String: Int] = [:]
        var lexer = SwiftTokens(source)
        while let token = lexer.next() {
            switch token {
            case let .identifier(name) where names.matchesIdentifier(name):
                out["\(file) | ident \(name)", default: 0] += 1
            case let .literal(text) where names.literals.contains(text.lowercased()):
                out["\(file) | literal \"\(text)\"", default: 0] += 1
            default:
                break
            }
        }
        return out
    }

    /// Every LLMTRANSPORT-01 key ("<file> | <func> | "x"" or ".x") has its
    /// HARNESS-03 key in the same file.
    static func assertCovers(old: [String: Int], new: [String: Int], line: UInt = #line) {
        for key in old.keys.sorted() {
            let parts = key.components(separatedBy: " | ")
            guard parts.count == 3, let what = parts.last else {
                XCTFail("unexpected LLMTRANSPORT-01 key \(key)", line: line)
                continue
            }
            let want = what.hasPrefix(".") ? "ident \(what.dropFirst())" : "literal \(what)"
            XCTAssertNotNil(new["\(parts[0]) | \(want)"], "\(key) is not caught by HARNESS-03", line: line)
        }
    }

    enum Token: Equatable {
        case identifier(String)
        /// A string literal without interpolation, its text as written.
        case literal(String)
    }

    /// The identifiers and plain string literals of a Swift source, comments
    /// (line and nested block) skipped. A literal with an interpolation is
    /// no literal, but the identifiers inside `\(…)` are; raw strings
    /// (`#"…"#`) and multi-line strings are read as literals.
    struct SwiftTokens {
        private enum Context {
            case code(parens: Int)
            case string(hashes: Int, multiline: Bool, text: String, interpolated: Bool)
        }

        private let chars: [Character]
        private var index = 0
        private var stack: [Context] = [.code(parens: 0)]
        private var pending: [Token] = []

        init(_ source: String) { chars = Array(source) }

        mutating func next() -> Token? {
            while pending.isEmpty, index < chars.count {
                if case let .string(hashes, multiline, text, interpolated)? = stack.last {
                    stringStep(hashes: hashes, multiline: multiline, text: text, interpolated: interpolated)
                } else {
                    codeStep()
                }
            }
            return pending.isEmpty ? nil : pending.removeFirst()
        }

        private func at(_ text: String, _ offset: Int = 0) -> Bool {
            let pattern = Array(text)
            let start = index + offset
            return start + pattern.count <= chars.count && Array(chars[start..<start + pattern.count]) == pattern
        }

        private mutating func stringStep(hashes: Int, multiline: Bool, text: String, interpolated: Bool) {
            let marks = String(repeating: "#", count: hashes)
            let closer = (multiline ? "\"\"\"" : "\"") + marks
            if at("\\" + marks + "(") {
                stack[stack.count - 1] = .string(hashes: hashes, multiline: multiline, text: text, interpolated: true)
                stack.append(.code(parens: 0))
                index += hashes + 2
            } else if at("\\" + marks) {
                let end = min(index + hashes + 2, chars.count)
                setText(text + String(chars[index..<end]), hashes, multiline, interpolated)
                index = end
            } else if at(closer) {
                stack.removeLast()
                index += closer.count
                if !interpolated { pending.append(.literal(text)) }
            } else {
                setText(text + String(chars[index]), hashes, multiline, interpolated)
                index += 1
            }
        }

        private mutating func setText(_ text: String, _ hashes: Int, _ multiline: Bool, _ interpolated: Bool) {
            stack[stack.count - 1] = .string(hashes: hashes, multiline: multiline, text: text, interpolated: interpolated)
        }

        private mutating func codeStep() {
            let char = chars[index]
            if at("//") {
                while index < chars.count, chars[index] != "\n" { index += 1 }
            } else if at("/*") {
                skipBlockComment()
            } else if char == "#" || char == "\"" {
                openString()
            } else if char == "`" {
                let start = index + 1
                index = start
                while index < chars.count, chars[index] != "`", chars[index] != "\n" { index += 1 }
                pending.append(.identifier(String(chars[start..<min(index, chars.count)])))
                index += 1
            } else if char.isLetter || char == "_" || char.isNumber {
                let start = index
                while index < chars.count, chars[index].isLetter || chars[index].isNumber || chars[index] == "_" {
                    index += 1
                }
                if !char.isNumber { pending.append(.identifier(String(chars[start..<index]))) }
            } else {
                parenStep(char)
                index += 1
            }
        }

        /// `(` and `)` inside an interpolation: the `)` that closes it
        /// returns to the string.
        private mutating func parenStep(_ char: Character) {
            guard stack.count > 1, case let .code(parens)? = stack.last else { return }
            if char == "(" { stack[stack.count - 1] = .code(parens: parens + 1) }
            if char == ")" {
                if parens == 0 { stack.removeLast() } else { stack[stack.count - 1] = .code(parens: parens - 1) }
            }
        }

        private mutating func skipBlockComment() {
            var depth = 0
            while index < chars.count {
                if at("/*") {
                    depth += 1
                    index += 2
                } else if at("*/") {
                    depth -= 1
                    index += 2
                    if depth == 0 { return }
                } else {
                    index += 1
                }
            }
        }

        /// A `"`, `"""` or `#…"` opener; a `#` without a quote (`#if`,
        /// `#available`) is skipped alone.
        private mutating func openString() {
            var hashes = 0
            while at("#", hashes) { hashes += 1 }
            guard at("\"", hashes) else {
                index += max(hashes, 1)
                return
            }
            let multiline = at("\"\"\"", hashes)
            index += hashes + (multiline ? 3 : 1)
            stack.append(.string(hashes: hashes, multiline: multiline, text: "", interpolated: false))
        }
    }

    // MARK: - Repository

    private static var repoRoot: URL {
        URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Core
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerDesktop
            .deletingLastPathComponent() // repository root
    }

    /// Every Swift source tree of the apps and their packages; test trees
    /// are not listed, so test sources stay out.
    static let sourceDirs = [
        "WatchtowerDesktop/Sources", "WatchtowerKit/Sources", "WatchtowerChatText/Sources", "WatchtowerChat/Sources",
        "WatchtowerInterface/Sources", "WatchtowerMobile/Sources", "WatchtowerMobile/NotifyContent",
        "WatchtowerMobile/NotifyService"
    ]

    /// A generated file (`make gen-agents`, `make gen-interface`) is out of
    /// the scan: its generator is checked on the Go side.
    static func isGenerated(_ rel: String) -> Bool {
        rel.hasSuffix(".generated.swift") || rel.contains("/Generated/")
    }

    nonisolated(unsafe) private static var cachedHits: [String: Int]?

    /// Scans the source trees once per test run.
    static func repoHits() throws -> [String: Int] {
        if let cachedHits { return cachedHits }
        let names = names()
        var out: [String: Int] = [:]
        let rootPath = repoRoot.standardizedFileURL.path
        for dir in sourceDirs {
            let files = try swiftFiles(in: dir)
            XCTAssertFalse(files.isEmpty, "\(dir) has no Swift files: the guard would pass vacuously")
            for url in files {
                let rel = String(url.standardizedFileURL.path.dropFirst(rootPath.count + 1))
                if isGenerated(rel) { continue }
                let text = try String(contentsOf: url, encoding: .utf8)
                out.merge(hits(in: text, file: rel, names: names)) { $0 + $1 }
            }
        }
        cachedHits = out
        return out
    }

    private static func swiftFiles(in dir: String) throws -> [URL] {
        let base = repoRoot.appendingPathComponent(dir)
        var isDir: ObjCBool = false
        guard FileManager.default.fileExists(atPath: base.path, isDirectory: &isDir), isDir.boolValue else {
            throw CocoaError(.fileNoSuchFile, userInfo: [NSFilePathErrorKey: base.path])
        }
        var walkError: Error?
        let walker = FileManager.default.enumerator(at: base, includingPropertiesForKeys: nil) { _, error in
            walkError = error
            return false
        }
        var out: [URL] = []
        while let url = walker?.nextObject() as? URL {
            if url.pathExtension == "swift" { out.append(url) }
        }
        if let walkError { throw walkError }
        return out
    }

    struct BaselineEntry {
        let count: Int
        let line: Int
    }

    /// "<file> | <kind> <name> | <count>" per line (Go's guard_baseline.txt
    /// format); `#` lines and blank lines are skipped. A bad count or a
    /// duplicate key fails.
    private static func readBaseline() throws -> [String: BaselineEntry] {
        let url = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .appendingPathComponent("Fixtures/harness_allow_swift.txt")
        let text = try String(contentsOf: url, encoding: .utf8)
        var out: [String: BaselineEntry] = [:]
        for (offset, raw) in text.components(separatedBy: "\n").enumerated() {
            let line = raw.trimmingCharacters(in: .whitespaces)
            if line.isEmpty || line.hasPrefix("#") { continue }
            guard let cut = line.range(of: " | ", options: .backwards),
                  line[..<cut.lowerBound].contains(" | "),
                  let count = Int(line[cut.upperBound...]), count > 0 else {
                XCTFail("harness_allow_swift.txt:\(offset + 1): want \"<file> | <kind> <name> | <count>\"")
                continue
            }
            let key = String(line[..<cut.lowerBound])
            XCTAssertNil(out[key], "\(key) is listed twice")
            out[key] = BaselineEntry(count: count, line: offset + 1)
        }
        return out
    }
}
