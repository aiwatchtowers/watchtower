import XCTest
@testable import WatchtowerCore

final class RecipeFrontmatterTests: XCTestCase {
    /// The sample the shared fixture holds; Go's
    /// `TestRecipe_ParsesSwiftWrittenFrontmatter` expects these fields.
    static let sample = RecipeFrontmatter(
        name: #"Mail: "triage" # weekly \ done — ok"#,
        trigger: .schedule("30 8 * * 1-5"),
        missed: "skip",
        concurrency: 2,
        permissions: ["gmail:read@work", "llm:light"],
        outputs: ["inbox", "report"],
        budgetTokens: 120_000,
        budgetMinutes: 10,
        pauseTimeoutHours: 24
    )

    private static let body = "Reads mail: every weekday.\n\n```js\n// ---\nconst a = 1;\n"
        + "output.inbox({ title: \"t\", body: \"b\" });\n```\n\n---\nTrailing notes.\n"

    /// Keys at an indent, in order (list items and `---` lines skipped).
    private func keys(_ text: String, indent: Int) -> [String] {
        text.split(separator: "\n").compactMap { line in
            let pad = line.prefix { $0 == " " }.count
            guard pad == indent, line != "---", !line.dropFirst(pad).hasPrefix("- ") else { return nil }
            return line.dropFirst(pad).split(separator: ":", maxSplits: 1).first.map(String.init)
        }
    }

    func testRenderOnlySpecKeys() {
        let text = RecipeFrontmatter.render(Self.sample)
        XCTAssertTrue(text.hasPrefix("---\n"))
        XCTAssertTrue(text.hasSuffix("\n---\n"))
        XCTAssertEqual(keys(text, indent: 0),
                       ["name", "trigger", "missed", "concurrency", "permissions", "outputs", "budget",
                        "pause_timeout_hours"])
        XCTAssertEqual(keys(text, indent: 2), ["schedule", "tokens", "minutes"])

        var button = Self.sample
        button.trigger = .button(label: "Release", confirm: true)
        button.permissions = []
        let buttonText = RecipeFrontmatter.render(button)
        XCTAssertEqual(keys(buttonText, indent: 2), ["button", "tokens", "minutes"])
        XCTAssertEqual(keys(buttonText, indent: 4), ["label", "confirm"])
        XCTAssertTrue(buttonText.contains("    confirm: true\n"))
        XCTAssertTrue(buttonText.contains("permissions: []\n"))

        var event = Self.sample
        event.trigger = .event(type: "gmail.new_messages", where: ["from": "*@example.com", "account": "work"])
        let eventText = RecipeFrontmatter.render(event)
        XCTAssertEqual(keys(eventText, indent: 4), ["type", "where"])
        XCTAssertTrue(eventText.contains("      \"account\": \"work\"\n      \"from\": \"*@example.com\"\n"),
                      "where keys are sorted and quoted")

        var manual = Self.sample
        manual.trigger = .manual
        XCTAssertTrue(RecipeFrontmatter.render(manual).contains("trigger:\n  manual: true\n"))
    }

    func testSpliceKeepsDescriptionAndScriptByteIdentical() {
        let original = "---\n# a comment the splice drops\nname: Old\ntrigger:\n  manual: true\n---\n" + Self.body
        let spliced = RecipeFrontmatter.splice(Self.sample, into: original)
        XCTAssertEqual(spliced, RecipeFrontmatter.render(Self.sample) + Self.body)

        let crlfBody = "Line one.\r\n\r\n```js\r\nconst a = 1;\r\n```\r\n"
        let crlf = "---\r\nname: Old\r\n---\r\n" + crlfBody
        XCTAssertEqual(Array(RecipeFrontmatter.splice(Self.sample, into: crlf).utf8),
                       Array((RecipeFrontmatter.render(Self.sample) + crlfBody).utf8))

        XCTAssertEqual(RecipeFrontmatter.splice(Self.sample, into: "No frontmatter.\n"),
                       RecipeFrontmatter.render(Self.sample) + "No frontmatter.\n")
        XCTAssertEqual(RecipeFrontmatter.block(in: original), "---\n# a comment the splice drops\nname: Old\ntrigger:\n  manual: true\n---\n")
        XCTAssertNil(RecipeFrontmatter.block(in: "---\nname: never closed\n"))
    }

    /// A Form-segment save carries the keys the form does not render —
    /// `artifacts:` and the start form's `inputs:` — through verbatim, nested
    /// lists and comments included, before the closing `---` (spec §5).
    func testSpliceKeepsInputsAndArtifacts() {
        let artifacts = "artifacts: living\n"
        let inputs = """
        inputs:
          # the project the report is about
          - key: project
            label: "Project"
            type: select
            options: ["ACME", "Globex"]
            default: "ACME"

          - key: note
            label: Note
            type: textarea
        """ + "\n"
        let unindented = "inputs:\n- key: days\n  label: Days\n  type: number\n  min: 1\n"
        let original = "---\n" + artifacts + "name: Old\n" + inputs
            + "# a comment above the next key\ntrigger:\n  manual: true\n---\n" + Self.body
        let spliced = RecipeFrontmatter.splice(Self.sample, into: original)
        let rendered = RecipeFrontmatter.render(Self.sample)
        XCTAssertEqual(spliced, String(rendered.dropLast("---\n".count)) + artifacts + inputs + "---\n" + Self.body)
        XCTAssertEqual(keys(String(RecipeFrontmatter.block(in: spliced) ?? ""), indent: 0),
                       keys(rendered, indent: 0) + ["artifacts", "inputs"])

        let flat = "---\nname: Old\n" + unindented + "trigger:\n  manual: true\n---\n" + Self.body
        XCTAssertEqual(RecipeFrontmatter.splice(Self.sample, into: flat),
                       String(rendered.dropLast("---\n".count)) + unindented + "---\n" + Self.body)

        let crlf = "---\r\nname: Old\r\nartifacts: living\r\ntrigger:\r\n  manual: true\r\n---\r\n" + Self.body
        XCTAssertEqual(RecipeFrontmatter.splice(Self.sample, into: crlf),
                       String(rendered.dropLast("---\n".count)) + "artifacts: living\r\n---\n" + Self.body)

        // A second splice keeps them once, not twice.
        XCTAssertEqual(RecipeFrontmatter.splice(Self.sample, into: spliced), spliced)
    }

    /// `splice(sample, into:)` of a frontmatter holding `old` (between
    /// `name:` and `trigger:`, or `tail` before the closing `---`), compared
    /// with the rendered sample plus `kept` before the closing `---`.
    private func assertSpliceKeeps(
        _ kept: String,
        from old: String,
        tail: String = "",
        file: StaticString = #filePath,
        line: UInt = #line
    ) {
        let original = "---\nname: Old\n" + old + "trigger:\n  manual: true\n" + tail + "---\n" + Self.body
        let rendered = RecipeFrontmatter.render(Self.sample)
        XCTAssertEqual(RecipeFrontmatter.splice(Self.sample, into: original),
                       String(rendered.dropLast("---\n".count)) + kept + "---\n" + Self.body,
                       file: file, line: line)
    }

    /// Go's parser reads a quoted or spaced key as the same key, so splice
    /// does too; a longer name is another key.
    func testSpliceKeepsQuotedAndSpacedKeys() {
        let field = "  - {key: a, label: A, type: text}\n"
        for block in ["\"inputs\":\n" + field, "'inputs':\n" + field, "inputs :\n" + field,
                      "artifacts : living\n", "\"artifacts\": living\n", "'artifacts' : living\n"] {
            assertSpliceKeeps(block, from: block)
        }
        assertSpliceKeeps("", from: "inputs_x:\n" + field + "artifacts_y: living\n")
    }

    /// A flow collection continued at column 0 is one value, kept whole.
    func testSpliceKeepsFlowInputsContinuedAtColumnZero() {
        let bracketed = "inputs: [\n{key: a, label: \"A [x]\", type: text},\n{key: b, label: 'B''s', type: toggle}\n]\n"
        assertSpliceKeeps(bracketed, from: bracketed)
        let split = "inputs: [{key: a,\nlabel: b, type: text}]\n"
        assertSpliceKeeps(split, from: split)
    }

    /// A `|+` default keeps its trailing blank lines: they are its value.
    func testSpliceKeepsBlockScalarWithTrailingBlankLines() {
        let block = "inputs:\n  - key: note\n    label: Note\n    type: textarea\n    default: |+\n"
            + "      line one\n\n      line two [\n\n\n"
        assertSpliceKeeps(block, from: block)
        let folded = "artifacts: >-\n  living\n\n"
        assertSpliceKeeps(folded, from: folded)
    }

    /// A comment after the kept block's last value, right before the closing
    /// `---`, belongs to no key and is dropped; the kept bytes stay whole.
    func testSpliceDropsTrailingCommentBeforeClosingFence() {
        let block = "inputs:\n  - {key: a, label: A, type: text}\n"
        assertSpliceKeeps(block, from: "", tail: block + "# trailing note\n")
    }

    func testQuotesSpecialCharacters() {
        var f = Self.sample
        f.name = "a: b # c"
        f.trigger = .schedule("*/5 * * * *")
        let text = RecipeFrontmatter.render(f)
        XCTAssertTrue(text.contains("name: \"a: b # c\"\n"))
        XCTAssertTrue(text.contains("  schedule: \"*/5 * * * *\"\n"))

        XCTAssertEqual(RecipeFrontmatter.quoted(#"say "hi" \ bye"#), #""say \"hi\" \\ bye""#)
        XCTAssertEqual(RecipeFrontmatter.quoted("two\nlines\tand\u{7}bell"), #""two\nlines\tand\u0007bell""#)
        XCTAssertEqual(RecipeFrontmatter.quoted("Ünïcode — ok"), "\"Ünïcode — ok\"")
    }

    /// The Swift half of the dual path: Go parses this file to `sample`'s fields.
    func testRenderMatchesSharedFixture() throws {
        let fixture = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Core
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerDesktop
            .deletingLastPathComponent() // repo root
            .appendingPathComponent("internal/automations/testdata/recipes/swift_written.md")
        let data = try Data(contentsOf: fixture)
        XCTAssertEqual(Array(RecipeFrontmatter.render(Self.sample).utf8), Array(data))
    }

    func testRoundTripKeepsSummary() {
        var f = Self.sample
        f.summary = #"Your "brief" and plan"#
        let text = RecipeFrontmatter.render(f) + Self.body
        XCTAssertEqual(RecipeFrontmatter.summary(in: text), #"Your "brief" and plan"#)
        XCTAssertEqual(Array(keys(RecipeFrontmatter.render(f), indent: 0).prefix(2)), ["name", "summary"])
        // Fields that say nothing about the summary keep the recipe's own.
        XCTAssertEqual(RecipeFrontmatter.splice(Self.sample, into: text), text)
        // An explicit empty summary removes it.
        f.summary = ""
        XCTAssertNil(RecipeFrontmatter.summary(in: RecipeFrontmatter.splice(f, into: text)))
        XCTAssertEqual(RecipeFrontmatter.summary(in: "---\nname: a\nsummary: 'it''s fine'\n---\nx\n"), "it's fine")
        XCTAssertEqual(RecipeFrontmatter.summary(in: "---\nname: a\nsummary: plain words\n---\nx\n"), "plain words")
    }

    func testTriggerFromSpecJSON() {
        XCTAssertEqual(RecipeFrontmatter.trigger(kind: "schedule", specJSON: #"{"schedule":"0 9 * * 1-5"}"#),
                       .schedule("0 9 * * 1-5"))
        XCTAssertEqual(RecipeFrontmatter.trigger(kind: "button", specJSON: #"{"button":{"label":"Go","confirm":true}}"#),
                       .button(label: "Go", confirm: true))
        XCTAssertEqual(
            RecipeFrontmatter.trigger(kind: "event", specJSON: #"{"event":{"type":"gmail.new_messages","where":{"a":"b"}}}"#),
            .event(type: "gmail.new_messages", where: ["a": "b"])
        )
        XCTAssertEqual(RecipeFrontmatter.trigger(kind: "manual", specJSON: #"{"manual":true}"#), .manual)
    }
}
