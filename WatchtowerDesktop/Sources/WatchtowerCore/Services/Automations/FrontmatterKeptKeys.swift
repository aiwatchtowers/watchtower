import Foundation

/// The top-level keys of a recipe's frontmatter block that
/// `RecipeFrontmatter.splice` carries over verbatim, since the edit form does
/// not edit them: `artifacts:`, the start form's `inputs:` and a watch's
/// `instruction_origin:`. A line scanner
/// that knows just enough YAML to find those keys the way Go's parser reads
/// them (quoted or spaced: `"inputs":`, `inputs :`) and to keep each value
/// whole — flow collections continued at any column, block scalars with their
/// trailing blank lines. It never interprets a value; Go's parser judges the
/// spliced text.
enum FrontmatterKeptKeys {
    static let names: Set<String> = ["artifacts", "inputs", "instruction_origin"]

    /// The kept keys' lines of `block` (the frontmatter, `---` lines
    /// included), each `\n`-terminated. Blank and column-0 comment lines after
    /// a key's last value line belong to the next key and stay out.
    static func text(in block: Substring) -> String {
        // Split on "\n" alone (a CRLF line keeps its "\r"): a Substring split
        // would see "\r\n" as one Character and never split it.
        var lines = block.components(separatedBy: "\n").dropFirst()
        if lines.last?.isEmpty == true { lines = lines.dropLast() }
        var scanner = LineScanner()
        for line in lines.dropLast() { scanner.feed(line) }
        return scanner.kept.map { $0 + "\n" }.joined()
    }

    /// The key a column-0 line opens, decoded: `"inputs":`, `'inputs':` and
    /// `inputs :` are all `inputs`. nil when the line opens no key.
    static func topLevelKey(_ line: String) -> String? {
        guard let first = line.first else { return nil }
        if first == "\"" || first == "'" {
            let afterOpen = line.index(after: line.startIndex)
            guard let close = line[afterOpen...].firstIndex(of: first) else { return nil }
            let rest = line[line.index(after: close)...].drop { $0 == " " || $0 == "\t" }
            return rest.first == ":" ? String(line[afterOpen..<close]) : nil
        }
        var from = line.startIndex
        while let colon = line[from...].firstIndex(of: ":") {
            let next = line.index(after: colon)
            if next == line.endIndex || line[next].isWhitespace {
                return line[..<colon].trimmingCharacters(in: .whitespaces)
            }
            from = next
        }
        return nil
    }

    private struct LineScanner {
        private(set) var kept: [String] = []
        private var pending: [String] = []
        private var keeping = false
        private var flow = FlowState()
        /// The indent of the line that opened a block scalar (`|`, `>-`…):
        /// blank lines and lines indented deeper are its content.
        private var scalarIndent: Int?

        mutating func feed(_ line: String) {
            if let indent = scalarIndent {
                if isBlank(line) || leadingSpaces(line) > indent {
                    keep(line)
                    return
                }
                scalarIndent = nil
            }
            if !flow.isOpen {
                if isBlank(line) || line.first == "#" {
                    if keeping { pending.append(line) }
                    return
                }
                if let first = line.first, first != " ", first != "\t", first != "-" {
                    pending = []
                    keeping = topLevelKey(line).map(FrontmatterKeptKeys.names.contains) ?? false
                }
            }
            keep(line)
            let content = flow.scan(line)
            if !flow.isOpen, opensBlockScalar(content) { scalarIndent = leadingSpaces(line) }
        }

        private mutating func keep(_ line: String) {
            if keeping { kept += pending + [line] }
            pending = []
        }

        private func isBlank(_ line: String) -> Bool { line.allSatisfy(\.isWhitespace) }

        private func leadingSpaces(_ line: String) -> Int { line.prefix { $0 == " " }.count }

        /// Whether `content` (a line without its comment) ends in a block
        /// scalar indicator that is a value: `key: |+`, `- >-`.
        private func opensBlockScalar(_ content: Substring) -> Bool {
            let trimmed = content.trimmingCharacters(in: .whitespacesAndNewlines)
            let token = trimmed.split(whereSeparator: \.isWhitespace).last.map(String.init) ?? ""
            guard let head = token.first, head == "|" || head == ">" else { return false }
            let modifiers = token.dropFirst()
            let signs = modifiers.filter { "+-".contains($0) }.count
            let digits = modifiers.filter { "123456789".contains($0) }.count
            guard signs <= 1, digits <= 1, signs + digits == modifiers.count else { return false }
            let before = trimmed.dropLast(token.count).trimmingCharacters(in: .whitespaces)
            return before.isEmpty || before.hasSuffix(":") || before.hasSuffix("-") || before.hasSuffix("?")
        }
    }

    /// Flow-collection depth, an open quoted string and whether a node starts
    /// next, carried across lines. A quote or a bracket opens something only
    /// where a node starts: at a line's start, after `key: ` or `- ` in block
    /// context; after `[`, `{`, `,` or a value `:` inside a flow collection.
    /// Inside a plain scalar (`Owner's`, `report, 'tis`, `a [b`) they are text.
    private struct FlowState {
        private var depth = 0
        private var quote: Character?
        private var escaped = false
        private var atNodeStart = true
        /// The last node was quoted or a closed collection, so a `:` right
        /// after it is a value indicator even without a space (`{"k":"v"}`).
        private var afterJSONNode = false
        /// Inside a node property (`&anchor`, `!tag`, `!!str`): the node
        /// starts after it.
        private var inProperty = false

        var isOpen: Bool { depth > 0 || quote != nil }

        /// Scans `line` and returns it without a trailing comment.
        mutating func scan(_ line: String) -> Substring {
            if !isOpen { atNodeStart = true }
            inProperty = false
            let chars = Array(line)
            var spaced = true
            var index = 0
            while index < chars.count {
                let ch = chars[index]
                let next: Character? = index + 1 < chars.count ? chars[index + 1] : nil
                index += 1
                if quote != nil {
                    index += scanQuoted(ch, next: next)
                    spaced = false
                    continue
                }
                if ch.isWhitespace {
                    spaced = true
                    inProperty = false
                    continue
                }
                if ch == "#", spaced { return line.prefix(index - 1) }
                spaced = false
                scanNode(ch, next: next)
            }
            return line[...]
        }

        /// One character inside a quoted scalar; returns how many more
        /// characters it consumed (a `''` escape).
        private mutating func scanQuoted(_ ch: Character, next: Character?) -> Int {
            if escaped {
                escaped = false
            } else if quote == "\"", ch == "\\" {
                escaped = true
            } else if ch == quote {
                if quote == "'", next == "'" { return 1 }
                quote = nil
                atNodeStart = false
                afterJSONNode = true
            }
            return 0
        }

        /// One non-blank character outside a quoted scalar.
        private mutating func scanNode(_ ch: Character, next: Character?) {
            if inProperty {
                guard depth > 0, ",[]{}".contains(ch) else { return }
                inProperty = false
            }
            if atNodeStart, ch == "&" || ch == "!" {
                inProperty = true
                return
            }
            let nextEndsPlain = next.map { $0.isWhitespace || (depth > 0 && ",[]{}".contains($0)) } ?? true
            if ch == ":", nextEndsPlain || (depth > 0 && afterJSONNode) {
                atNodeStart = true
                afterJSONNode = false
                return
            }
            if depth > 0, ch == "," {
                atNodeStart = true
                afterJSONNode = false
                return
            }
            if depth > 0, ch == "]" || ch == "}" {
                depth -= 1
                atNodeStart = false
                afterJSONNode = true
                return
            }
            // A `- ` or `? ` indicator: the node starts after it.
            guard atNodeStart, !((ch == "-" || ch == "?") && (next?.isWhitespace ?? true)) else { return }
            if ch == "[" || ch == "{" {
                depth += 1
                return
            }
            if ch == "\"" || ch == "'" { quote = ch }
            atNodeStart = false
            afterJSONNode = false
        }
    }
}
