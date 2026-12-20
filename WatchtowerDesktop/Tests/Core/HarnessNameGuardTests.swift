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

    /// BEHAVIOR HARNESS-03 — see docs/inventory/harness.md
    /// Compares the baseline with the one at the merge base with a base
    /// branch (Go's `TestHARNESS03_BaselineNoWiderThanBase`): an entry the
    /// base lacks or a count above the base's fails, so a swap at the same
    /// total does too. Skipped, naming each ref's reason, when git is
    /// missing or no ref gives a merge base other than HEAD that holds the
    /// baseline — the case until this file first reaches a base branch.
    func testHARNESS03BaselineNoWiderThanBase() throws {
        guard let head = try Self.runGit(["rev-parse", "HEAD"]) else { throw XCTSkip("no git or no HEAD") }
        let explicit = ProcessInfo.processInfo.environment["WATCHTOWER_HARNESS_GUARD_BASE"] ?? ""
        let found = try Self.guardBase(git: Self.runGit, head: head, explicit: explicit)
        guard !found.ref.isEmpty else { throw XCTSkip(found.why) }
        let base = Self.parseBaseline(found.raw, name: "\(found.rev):\(Self.baselinePath)")
        let cur = try Self.readBaseline()
        for failure in Self.compareWithBase(base: base.mapValues(\.count), cur: cur.mapValues(\.count)) {
            XCTFail(failure)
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

    /// A neutral source — a name only inside a longer word, a longer text
    /// (a fixed part of an interpolated literal included) or a comment — has
    /// no hit.
    func testHARNESS03NeutralSourceHasNoHit() {
        let source = """
        // claude, codex and ollama in a comment
        let encodexed = "a claude session"
        let claudeai = "\\(name) a claude session"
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

    /// Literals compare by value: escapes decoded (a raw string keeps its
    /// backslashes but for `\#…`), a multi-line literal's indentation and
    /// line continuations applied.
    func testHARNESS03LiteralsCompareByValue() {
        let source = #"""
        let a = "co\u{64}ex"
        let b = """
            claude
            """
        let c = """
            Ol\
            lama
            """
        let d = #"\#u{63}odex"#
        let e = #"co\dex"#
        let f = "\"claude\""
        """#
        let got = Self.hits(in: source, file: "X.swift", names: Self.names())
        let want: [String: Int] = [
            #"X.swift | literal "codex""#: 2,
            #"X.swift | literal "claude""#: 1,
            #"X.swift | literal "Ollama""#: 1
        ]
        XCTAssertEqual(got, want)
    }

    /// Each fixed part of an interpolated literal is checked on its own,
    /// as Go checks `"codex" + x`.
    func testHARNESS03InterpolatedSegments() {
        let source = #"""
        let a = "\(name)claude"
        let b = "codex\(name) and \(other)"
        let c = "\(x)" + "\(y) ollama \(z)"
        """#
        let got = Self.hits(in: source, file: "X.swift", names: Self.names())
        XCTAssertEqual(got, [#"X.swift | literal "claude""#: 1, #"X.swift | literal "codex""#: 1])
    }

    /// A regex literal's body (`#/…/#`) is skipped: a `/*`, a backtick or a
    /// quote in it opens nothing. Bare `/…/` literals are off in the Swift 5
    /// language mode every package builds in, so only the extended form is
    /// recognised.
    func testHARNESS03RegexLiteralsSkipped() throws {
        let source = """
        let r = #/a/*b/#
        let s = ##/"x"/##
        let m = #/
          a # `quote
          /#
        let longest = text.matches(of: #/`+/#).contains(codexName)
        let x = "codex"
        """
        let got = Self.hits(in: source, file: "X.swift", names: Self.names())
        XCTAssertEqual(got, [#"X.swift | literal "codex""#: 1, "X.swift | ident codexName": 1])
        // The line shapes of the three production files that carry a regex,
        // as self-contained fixtures.
        let line = "let longest = text.matches(of: #/`+/#).map { $0.output.count }.max() ?? 0"
        func tokens(_ source: String) -> [Token] {
            var lexer = SwiftTokens(source)
            var out: [Token] = []
            while let token = lexer.next() { out.append(token) }
            return out
        }
        let want: [Token] = ["let", "longest", "text", "matches", "of", "map", "output", "count", "max"]
            .map { .identifier($0) }
        let tail = "let x = \"claude\""
        XCTAssertEqual(tokens(line), want)
        XCTAssertEqual(tokens(line + "\n" + tail), want + tokens(tail))
        XCTAssertEqual(tokens("    " + line + " // tail"), want)
        let after = Self.hits(in: line + "\nlet x = \"claude\"", file: "X.swift", names: Self.names())
        XCTAssertEqual(after, [#"X.swift | literal "claude""#: 1])
    }

    /// An escaped `/` inside a raw regex does not close it, and the scan
    /// after the regex stays in sync.
    func testHARNESS03RegexEscapedSlash() {
        let source = "let r = #/a\\/#codex/#\nlet x = \"claude\"\n"
        let got = Self.hits(in: source, file: "X.swift", names: Self.names())
        XCTAssertEqual(got, [#"X.swift | literal "claude""#: 1])
    }

    /// A multi-line literal opened by CR or CRLF alone drops its opening line.
    func testHARNESS03MultilineOpenerCR() {
        for newline in ["\r", "\r\n", "\n"] {
            let source = "let x = \"\"\"" + newline + "codex" + newline + "\"\"\"" + newline
            let got = Self.hits(in: source, file: "X.swift", names: Self.names())
            XCTAssertEqual(got, [#"X.swift | literal "codex""#: 1], "newline \(newline.debugDescription)")
        }
    }

    /// git output: a failure is no blob, a blob that is not UTF-8 is an error.
    func testHARNESS03GitOutputDecode() {
        XCTAssertEqual(Self.decodeGitOutput(status: 0, data: Data(" abc\n".utf8)), .text("abc"))
        XCTAssertEqual(Self.decodeGitOutput(status: 128, data: Data("abc".utf8)), .missing)
        XCTAssertEqual(Self.decodeGitOutput(status: 0, data: Data([0xff, 0xfe, 0x41])), .invalidUTF8)
    }

    /// A line comment ends at "\r\n" and "\r" as well as "\n".
    func testHARNESS03LineCommentEndsAtCRLF() {
        let source = "// a comment\r\nlet x = \"codex\"\r\n// another\rlet y = \"claude\"\n"
        let got = Self.hits(in: source, file: "X.swift", names: Self.names())
        XCTAssertEqual(got, [#"X.swift | literal "codex""#: 1, #"X.swift | literal "claude""#: 1])
    }

    /// A baseline entry the merge base lacks, or a count above the base's,
    /// fails — a swap at the same total included.
    func testHARNESS03CompareWithBase() {
        let base = ["a.swift | ident codexHome": 2, "b.swift | ident codexHome": 1]
        XCTAssertEqual(Self.compareWithBase(base: base, cur: ["a.swift | ident codexHome": 1]), [])
        for (name, cur) in [
            "new entry": ["a.swift | ident codexHome": 1, "c.swift | ident codexHome": 2],
            "raised count": ["a.swift | ident codexHome": 1, "b.swift | ident codexHome": 2]
        ] {
            XCTAssertFalse(Self.compareWithBase(base: base, cur: cur).isEmpty, "\(name) at the same total passed")
        }
    }

    /// The base resolution, on fake git lookups (Go's `TestHARNESS03_GuardBase`).
    func testHARNESS03GuardBase() {
        let head = "h"
        let file = ":" + Self.baselinePath
        struct Case {
            let name: String, explicit: String, mergeBases: [String: String], files: [String], want: String
            init(_ name: String, _ explicit: String, _ mergeBases: [String: String], _ files: [String], _ want: String) {
                (self.name, self.explicit, self.mergeBases, self.files, self.want) = (name, explicit, mergeBases, files, want)
            }
        }
        let cases: [Case] = [
            Case("first ref wins", "", ["feature/harness-modules": "a", "origin/main": "b"], ["a", "b"],
                 "feature/harness-modules"),
            Case("merge base is HEAD: next ref", "", ["feature/harness-modules": head, "origin/main": "b"], ["b"],
                 "origin/main"),
            Case("no file at the base: next ref", "",
                 ["feature/harness-modules": "a", "origin/feature/harness-modules": "c"], ["c"],
                 "origin/feature/harness-modules"),
            Case("no ref usable", "", ["feature/harness-modules": head, "origin/main": "b"], [], ""),
            Case("explicit ref is authoritative", "x", ["x": "a", "feature/harness-modules": "b"], ["b"], ""),
            Case("explicit ref used", "x", ["x": "a"], ["a"], "x")
        ]
        for tc in cases {
            let git: ([String]) -> String? = { args in
                switch args.first {
                case "merge-base": tc.mergeBases[args[2]]
                case "show": tc.files.contains { args[1] == $0 + file } ? "baseline" : nil
                default: nil
                }
            }
            let got = Self.guardBase(git: git, head: head, explicit: tc.explicit)
            XCTAssertEqual(got.ref, tc.want, "\(tc.name): \(got.why)")
            if tc.want.isEmpty {
                XCTAssertFalse(got.why.isEmpty, "\(tc.name): a skip without a reason")
            } else {
                XCTAssertEqual(got.rev, tc.mergeBases[tc.want], tc.name)
                XCTAssertEqual(got.raw, "baseline", tc.name)
            }
        }
        // Output git cannot decode stops base selection: no next ref, no skip.
        var tried: [String] = []
        let broken: ([String]) throws -> String? = { args in
            tried.append(args[2 < args.count ? 2 : 1])
            if args.first == "show" { throw GitOutputError(args: args) }
            return "a"
        }
        XCTAssertThrowsError(try Self.guardBase(git: broken, head: head, explicit: ""))
        XCTAssertEqual(tried.count, 2, "base selection went past the undecodable output: \(tried)")
    }

    /// Only the listed generated files are out of the scan, and each one
    /// carries its generator's header, so a hand-written file cannot ride
    /// the exemption.
    func testHARNESS03GeneratedFilesListed() throws {
        XCTAssertEqual(Self.generatedFiles.count, 4)
        for rel in Self.generatedFiles {
            let text = try String(contentsOf: Self.repoRoot.appendingPathComponent(rel), encoding: .utf8)
            let first = text.prefix { $0 != "\n" }
            XCTAssertTrue(
                first.hasPrefix("// Code generated by") && first.hasSuffix("DO NOT EDIT."),
                "\(rel) has no generator header: \(first)"
            )
            XCTAssertTrue(Self.isGenerated(rel), rel)
        }
        XCTAssertFalse(Self.isGenerated("WatchtowerDesktop/Sources/Services/Hand.generated.swift"))
        XCTAssertFalse(Self.isGenerated("WatchtowerInterface/Sources/WatchtowerInterface/Generated/Hand.swift"))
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
        var memo: [String: Bool] = [:]
        return hits(in: source, file: file, names: names, memo: &memo)
    }

    /// `memo` keeps each identifier's match across calls: splitting every
    /// identifier into words again would dominate the repository scan.
    static func hits(in source: String, file: String, names: NameSet, memo: inout [String: Bool]) -> [String: Int] {
        var out: [String: Int] = [:]
        var lexer = SwiftTokens(source)
        while let token = lexer.next() {
            switch token {
            case let .identifier(name):
                let matched = memo[name] ?? names.matchesIdentifier(name)
                memo[name] = matched
                if matched { out["\(file) | ident \(name)", default: 0] += 1 }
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
        /// A string literal's value (escapes decoded, a multi-line
        /// literal's indentation stripped); for an interpolated literal,
        /// each fixed part between interpolations on its own.
        case literal(String)
    }

    /// The identifiers and string literal values of a Swift source, comments
    /// (line and nested block) and regex literals (`#/…/#`) skipped. The
    /// identifiers inside an interpolation `\(…)` are read as code; raw
    /// strings (`#"…"#`) and multi-line strings are read as literals.
    struct SwiftTokens {
        private struct StringState {
            let hashes: Int
            let multiline: Bool
            /// Where the current fixed part starts.
            var partStart: Int
            /// The fixed parts closed by an interpolation so far.
            var parts: [Range<Int>] = []
        }

        private enum Context {
            case code(parens: Int)
            case string(StringState)
        }

        // ASCII bytes the lexer looks at; the source is read as UTF-8.
        private static let slash = UInt8(ascii: "/"), star = UInt8(ascii: "*"), hash = UInt8(ascii: "#")
        private static let quote = UInt8(ascii: "\""), backslash = UInt8(ascii: "\\"), tick = UInt8(ascii: "`")
        private static let lf = UInt8(ascii: "\n"), cr = UInt8(ascii: "\r"), space = UInt8(ascii: " ")
        private static let tab = UInt8(ascii: "\t"), underscore = UInt8(ascii: "_")
        private static let openParen = UInt8(ascii: "("), closeParen = UInt8(ascii: ")")

        private let bytes: [UInt8]
        private var index = 0
        private var stack: [Context] = [.code(parens: 0)]
        private var pending: [Token] = []

        init(_ source: String) { bytes = Array(source.utf8) }

        mutating func next() -> Token? {
            while pending.isEmpty, index < bytes.count {
                if case let .string(state)? = stack.last {
                    stringStep(state)
                } else {
                    codeStep()
                }
            }
            return pending.isEmpty ? nil : pending.removeFirst()
        }

        private func byte(_ pos: Int) -> UInt8? { pos < bytes.count ? bytes[pos] : nil }

        /// UTF-8 bytes cut from the source at ASCII boundaries, or built of
        /// whole scalars: always valid, so the non-failable decode repairs
        /// nothing.
        private static func text<Bytes: Collection>(_ bytes: Bytes) -> String where Bytes.Element == UInt8 {
            // swiftlint:disable:next optional_data_string_conversion
            String(decoding: bytes, as: UTF8.self)
        }

        private static func isNewline(_ byte: UInt8) -> Bool { byte == lf || byte == cr }
        private static func isBlank(_ byte: UInt8) -> Bool { byte == space || byte == tab }

        /// A letter, digit, `_` or any non-ASCII byte (Swift identifiers
        /// may hold Unicode letters).
        private static func isWord(_ byte: UInt8) -> Bool {
            byte >= 0x80 || byte == underscore || (byte >= 0x30 && byte <= 0x39)
                || ((byte | 0x20) >= 0x61 && (byte | 0x20) <= 0x7A)
        }

        /// `count` `#` bytes start at `pos`.
        private func hashes(_ count: Int, at pos: Int) -> Bool {
            guard pos + count <= bytes.count else { return false }
            var cur = pos
            while cur < pos + count {
                if bytes[cur] != Self.hash { return false }
                cur += 1
            }
            return true
        }

        /// A `\` followed by the string's `#`s — an escape or an
        /// interpolation; any other backslash is text.
        private func isEscape(at pos: Int, hashes count: Int) -> Bool {
            bytes[pos] == Self.backslash && hashes(count, at: pos + 1)
        }

        /// The string's closing delimiter (`"`, `"""`, then its `#`s)
        /// starts at `index`.
        private func isCloser(_ state: StringState) -> Bool {
            let quotes = state.multiline ? 3 : 1
            for offset in 0..<quotes where byte(index + offset) != Self.quote { return false }
            return hashes(state.hashes, at: index + quotes)
        }

        private mutating func stringStep(_ state: StringState) {
            // Plain text runs to the next backslash or quote in one loop.
            while index < bytes.count, bytes[index] != Self.backslash, bytes[index] != Self.quote { index += 1 }
            guard index < bytes.count else { return }
            if isEscape(at: index, hashes: state.hashes) {
                let after = index + 1 + state.hashes
                if byte(after) == Self.openParen {
                    var state = state
                    state.parts.append(state.partStart..<index)
                    stack[stack.count - 1] = .string(state)
                    stack.append(.code(parens: 0))
                }
                index = min(after + 1, bytes.count)
            } else if isCloser(state) {
                stack.removeLast()
                let closer = index
                let parts = state.parts + [state.partStart..<closer]
                index += (state.multiline ? 3 : 1) + state.hashes
                for value in values(parts, state: state, closer: closer) where !value.isEmpty {
                    pending.append(.literal(value))
                }
            } else {
                index += 1
            }
        }

        private mutating func codeStep() {
            let char = bytes[index]
            if Self.isBlank(char) || Self.isNewline(char) {
                while index < bytes.count, Self.isBlank(bytes[index]) || Self.isNewline(bytes[index]) { index += 1 }
                return
            }
            let nextByte = byte(index + 1)
            if char == Self.slash, nextByte == Self.slash {
                while index < bytes.count, !Self.isNewline(bytes[index]) { index += 1 }
            } else if char == Self.slash, nextByte == Self.star {
                skipBlockComment()
            } else if char == Self.hash || char == Self.quote {
                openStringOrRegex()
            } else if char == Self.tick {
                let start = index + 1
                index = start
                while index < bytes.count, bytes[index] != Self.tick, !Self.isNewline(bytes[index]) { index += 1 }
                pending.append(.identifier(Self.text(bytes[start..<index])))
                index += 1
            } else if Self.isWord(char) {
                let start = index
                while index < bytes.count, Self.isWord(bytes[index]) { index += 1 }
                if !(char >= 0x30 && char <= 0x39) {
                    pending.append(.identifier(Self.text(bytes[start..<index])))
                }
            } else {
                parenStep(char)
                index += 1
            }
        }

        /// `(` and `)` inside an interpolation: the `)` that closes it
        /// returns to the string, whose next fixed part starts after it.
        private mutating func parenStep(_ char: UInt8) {
            guard stack.count > 1, case let .code(parens)? = stack.last else { return }
            if char == Self.openParen { stack[stack.count - 1] = .code(parens: parens + 1) }
            guard char == Self.closeParen else { return }
            if parens > 0 {
                stack[stack.count - 1] = .code(parens: parens - 1)
                return
            }
            stack.removeLast()
            if case var .string(state)? = stack.last {
                state.partStart = index + 1
                stack[stack.count - 1] = .string(state)
            }
        }

        private mutating func skipBlockComment() {
            var depth = 0
            while index < bytes.count {
                let next = byte(index + 1)
                if bytes[index] == Self.slash, next == Self.star {
                    depth += 1
                    index += 2
                } else if bytes[index] == Self.star, next == Self.slash {
                    depth -= 1
                    index += 2
                    if depth == 0 { return }
                } else {
                    index += 1
                }
            }
        }

        /// A `"`, `"""` or `#…"` string opener, or a `#…/` regex literal
        /// skipped up to its `/#…`; a `#` with neither (`#if`,
        /// `#available`) is skipped alone.
        private mutating func openStringOrRegex() {
            var count = 0
            while byte(index + count) == Self.hash { count += 1 }
            if count > 0, byte(index + count) == Self.slash {
                index += count + 1
                while index < bytes.count, !(bytes[index] == Self.slash && hashes(count, at: index + 1)) {
                    index += bytes[index] == Self.backslash ? 2 : 1
                }
                index = min(index + 1 + count, bytes.count)
                return
            }
            guard byte(index + count) == Self.quote else {
                index += max(count, 1)
                return
            }
            let multiline = byte(index + count + 1) == Self.quote && byte(index + count + 2) == Self.quote
            index += count + (multiline ? 3 : 1)
            stack.append(.string(StringState(hashes: count, multiline: multiline, partStart: index)))
        }

        // MARK: Values

        /// The decoded value of each fixed part. A multi-line literal drops
        /// its opening line and its closing line, and strips the closing
        /// delimiter's indentation from every line.
        private func values(_ parts: [Range<Int>], state: StringState, closer: Int) -> [String] {
            guard state.multiline else {
                return parts.map { decode($0, state: state, indent: 0, atLineStart: false).value }
            }
            var indent = 0
            var lastLineEnd = closer
            while lastLineEnd > 0, Self.isBlank(bytes[lastLineEnd - 1]) {
                lastLineEnd -= 1
                indent += 1
            }
            if lastLineEnd > 0, bytes[lastLineEnd - 1] == Self.lf { lastLineEnd -= 1 }
            if lastLineEnd > 0, bytes[lastLineEnd - 1] == Self.cr { lastLineEnd -= 1 }
            var out: [String] = []
            var atLineStart = true
            for (offset, part) in parts.enumerated() {
                var lower = part.lowerBound
                var upper = part.upperBound
                if offset == 0 {
                    while lower < upper, !Self.isNewline(bytes[lower]) { lower += 1 }
                    if lower < upper {
                        lower += bytes[lower] == Self.cr && lower + 1 < upper && bytes[lower + 1] == Self.lf ? 2 : 1
                    }
                }
                if offset == parts.count - 1 { upper = max(lower, min(upper, lastLineEnd)) }
                let decoded = decode(lower..<upper, state: state, indent: indent, atLineStart: atLineStart)
                out.append(decoded.value)
                atLineStart = decoded.atLineStart
            }
            return out
        }

        private func decode(
            _ range: Range<Int>, state: StringState, indent: Int, atLineStart start: Bool
        ) -> (value: String, atLineStart: Bool) {
            var out: [UInt8] = []
            var pos = range.lowerBound
            var atLineStart = start
            while pos < range.upperBound {
                if atLineStart {
                    var skipped = 0
                    while skipped < indent, pos < range.upperBound, Self.isBlank(bytes[pos]) {
                        pos += 1
                        skipped += 1
                    }
                    atLineStart = false
                    continue
                }
                let char = bytes[pos]
                if Self.isNewline(char) {
                    // "\r\n", "\r" and "\n" are one line break, read as "\n".
                    out.append(Self.lf)
                    pos += char == Self.cr && byte(pos + 1) == Self.lf ? 2 : 1
                    atLineStart = state.multiline
                    continue
                }
                guard isEscape(at: pos, hashes: state.hashes), pos + 1 + state.hashes < range.upperBound else {
                    out.append(char)
                    pos += 1
                    continue
                }
                pos += 1 + state.hashes
                pos = escape(at: pos, range: range, state: state, into: &out, atLineStart: &atLineStart)
            }
            return (Self.text(out), atLineStart)
        }

        /// Decodes the escape whose letter is at `pos`; returns the position
        /// after it.
        private func escape(
            at pos: Int, range: Range<Int>, state: StringState, into out: inout [UInt8], atLineStart: inout Bool
        ) -> Int {
            let escaped = bytes[pos]
            switch escaped {
            case UInt8(ascii: "n"): out.append(Self.lf)
            case UInt8(ascii: "t"): out.append(Self.tab)
            case UInt8(ascii: "r"): out.append(Self.cr)
            case UInt8(ascii: "0"): out.append(0)
            case UInt8(ascii: "u"):
                var cur = pos + 1
                guard byte(cur) == UInt8(ascii: "{") else { return cur }
                cur += 1
                let hexStart = cur
                while cur < range.upperBound, bytes[cur] != UInt8(ascii: "}") { cur += 1 }
                let hex = Self.text(bytes[hexStart..<cur])
                if let code = UInt32(hex, radix: 16), let scalar = Unicode.Scalar(code) {
                    out.append(contentsOf: Array(String(Character(scalar)).utf8))
                }
                return cur + 1
            default:
                // A line continuation: `\` and trailing blanks before a line
                // break join the next line.
                var end = pos
                while end < range.upperBound, Self.isBlank(bytes[end]) { end += 1 }
                if state.multiline, end < range.upperBound, Self.isNewline(bytes[end]) {
                    atLineStart = true
                    return end + (bytes[end] == Self.cr && byte(end + 1) == Self.lf ? 2 : 1)
                }
                out.append(escaped) // \\, \", \' and anything else: the byte itself
            }
            return pos + 1
        }
    }

    // MARK: - Repository

    static var repoRoot: URL {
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

    /// The generated files (`make gen-agents`, `make gen-interface`) left
    /// out of the scan: their generators are checked on the Go side.
    /// Listed by path, each pinned to its generator's header by
    /// `testHARNESS03GeneratedFilesListed`.
    static let generatedFiles = [
        "WatchtowerDesktop/Sources/WatchtowerCore/SessionAgent/AgentRegistryBundled.generated.swift",
        "WatchtowerInterface/Sources/WatchtowerInterface/Generated/InterfaceVersion.swift",
        "WatchtowerInterface/Sources/WatchtowerInterface/Generated/TowerCommands.swift",
        "WatchtowerInterface/Sources/WatchtowerInterface/Generated/TowerTypes.swift"
    ]

    static func isGenerated(_ rel: String) -> Bool {
        generatedFiles.contains(rel)
    }

    static let baselinePath = "WatchtowerDesktop/Tests/Core/Fixtures/harness_allow_swift.txt"

    /// The base branches tried, in order, when
    /// `$WATCHTOWER_HARNESS_GUARD_BASE` is unset (Go's
    /// `harnessGuardBaseRefs`).
    static let guardBaseRefs = ["feature/harness-modules", "origin/feature/harness-modules", "origin/main"]

    /// Picks the base the baseline is compared with, as Go's `guardBase`
    /// does: an explicit ref is the only one tried; otherwise the first ref
    /// whose merge base differs from HEAD and holds the baseline wins. With
    /// none, `ref` is empty and `why` says what each ref lacked.
    static func guardBase(
        git: ([String]) throws -> String?, head: String, explicit: String
    ) rethrows -> (ref: String, rev: String, raw: String, why: String) {
        var reasons: [String] = []
        for ref in explicit.isEmpty ? guardBaseRefs : [explicit] {
            guard let rev = try git(["merge-base", "HEAD", ref]) else {
                reasons.append("\(ref): no merge base")
                continue
            }
            if rev == head {
                reasons.append("\(ref): the merge base is HEAD itself")
                continue
            }
            guard let raw = try git(["show", "\(rev):\(baselinePath)"]) else {
                reasons.append("\(ref): merge base \(rev) has no \(baselinePath)")
                continue
            }
            return (ref, rev, raw, "")
        }
        return ("", "", "", "nothing to compare: " + reasons.joined(separator: "; "))
    }

    /// The failures of `cur` against the merge base's baseline: an entry the
    /// base lacks or a count above the base's (Go's `compareWithBase`).
    static func compareWithBase(base: [String: Int], cur: [String: Int]) -> [String] {
        cur.keys.sorted().compactMap { key in
            let count = cur[key] ?? 0
            guard let allowed = base[key] else {
                return "\(key) is not in the merge base's baseline: the baseline only shrinks — never add a line "
                    + "(HARNESS-03)"
            }
            return count > allowed
                ? "\(key) allows \(count), the merge base's baseline \(allowed): the baseline only shrinks (HARNESS-03)"
                : nil
        }
    }

    /// `git <args>` in the repository root, its trimmed output, or nil
    /// when git is missing or fails. Throws when git succeeds but prints
    /// bytes that are not UTF-8, so base selection stops there instead of
    /// taking it for a missing blob.
    static func runGit(_ args: [String]) throws -> String? {
        let process = Process()
        process.executableURL = URL(fileURLWithPath: "/usr/bin/env")
        process.arguments = ["git"] + args
        process.currentDirectoryURL = repoRoot
        let out = Pipe()
        process.standardOutput = out
        process.standardError = FileHandle.nullDevice
        do { try process.run() } catch { return nil }
        let data = out.fileHandleForReading.readDataToEndOfFile()
        process.waitUntilExit()
        switch decodeGitOutput(status: process.terminationStatus, data: data) {
        case .text(let text): return text
        case .missing: return nil
        case .invalidUTF8: throw GitOutputError(args: args)
        }
    }

    struct GitOutputError: Error, CustomStringConvertible {
        let args: [String]
        var description: String {
            "git \(args.joined(separator: " ")) printed bytes that are not UTF-8: the guard cannot read it"
        }
    }

    enum GitOutput: Equatable { case text(String), missing, invalidUTF8 }

    /// A failed git is `missing`; a successful one whose output is not UTF-8
    /// is `invalidUTF8`, never mistaken for a missing blob.
    static func decodeGitOutput(status: Int32, data: Data) -> GitOutput {
        guard status == 0 else { return .missing }
        guard let text = String(bytes: data, encoding: .utf8) else { return .invalidUTF8 }
        return .text(text.trimmingCharacters(in: .whitespacesAndNewlines))
    }

    nonisolated(unsafe) private static var cachedHits: [String: Int]?

    /// Scans the source trees once per test run.
    static func repoHits() throws -> [String: Int] {
        if let cachedHits { return cachedHits }
        let names = names()
        var out: [String: Int] = [:]
        let rootPath = repoRoot.standardizedFileURL.path
        var memo: [String: Bool] = [:]
        for dir in sourceDirs {
            let files = try swiftFiles(in: dir)
            XCTAssertFalse(files.isEmpty, "\(dir) has no Swift files: the guard would pass vacuously")
            for url in files {
                let rel = String(url.standardizedFileURL.path.dropFirst(rootPath.count + 1))
                if isGenerated(rel) { continue }
                let text = try String(contentsOf: url, encoding: .utf8)
                out.merge(hits(in: text, file: rel, names: names, memo: &memo)) { $0 + $1 }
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
    static func readBaseline() throws -> [String: BaselineEntry] {
        let text = try String(contentsOf: repoRoot.appendingPathComponent(baselinePath), encoding: .utf8)
        return parseBaseline(text, name: "harness_allow_swift.txt")
    }

    static func parseBaseline(_ text: String, name: String) -> [String: BaselineEntry] {
        var out: [String: BaselineEntry] = [:]
        for (offset, raw) in text.components(separatedBy: "\n").enumerated() {
            let line = raw.trimmingCharacters(in: .whitespaces)
            if line.isEmpty || line.hasPrefix("#") { continue }
            guard let cut = line.range(of: " | ", options: .backwards),
                  line[..<cut.lowerBound].contains(" | "),
                  let count = Int(line[cut.upperBound...]), count > 0 else {
                XCTFail("\(name):\(offset + 1): want \"<file> | <kind> <name> | <count>\"")
                continue
            }
            let key = String(line[..<cut.lowerBound])
            XCTAssertNil(out[key], "\(name): \(key) is listed twice")
            out[key] = BaselineEntry(count: count, line: offset + 1)
        }
        return out
    }
}
