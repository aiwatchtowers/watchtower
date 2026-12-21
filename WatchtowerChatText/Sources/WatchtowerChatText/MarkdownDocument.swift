import Foundation
import Markdown

public enum MarkdownTaskState: Hashable, Sendable { case none, checked, unchecked }

public enum MarkdownAlignment: Hashable, Sendable { case leading, center, trailing }

public struct MarkdownListItem: Hashable, Sendable {
    public let task: MarkdownTaskState
    public let blocks: [MarkdownBlock]

    public init(task: MarkdownTaskState, blocks: [MarkdownBlock]) {
        self.task = task
        self.blocks = blocks
    }
}

public struct MarkdownList: Hashable, Sendable {
    public let ordered: Bool
    public let start: Int
    public let items: [MarkdownListItem]

    public init(ordered: Bool, start: Int, items: [MarkdownListItem]) {
        self.ordered = ordered
        self.start = start
        self.items = items
    }
}

public struct MarkdownTable: Hashable, Sendable {
    public let header: [[MarkdownInline]]
    public let rows: [[[MarkdownInline]]]
    public let alignments: [MarkdownAlignment]

    public init(header: [[MarkdownInline]], rows: [[[MarkdownInline]]], alignments: [MarkdownAlignment]) {
        self.header = header
        self.rows = rows
        self.alignments = alignments
    }
}

public indirect enum MarkdownBlock: Hashable, Sendable {
    case heading(level: Int, inlines: [MarkdownInline])
    case paragraph([MarkdownInline])
    case code(language: String?, code: String)
    case list(MarkdownList)
    case quote([Self])
    case table(MarkdownTable)
    case rule
}

public indirect enum MarkdownInline: Hashable, Sendable {
    case text(String)
    case emphasis([Self])
    case strong([Self])
    case strikethrough([Self])
    case code(String)
    case link(destination: String, children: [Self])
    case lineBreak
    case softBreak
}

/// A top-level block and the 1-based source line it starts on; nil when
/// cmark gave the block no range (prose running straight into a table).
public struct MarkdownSourceBlock: Sendable {
    public let line: Int?
    public let block: MarkdownBlock
}

/// swift-markdown (cmark-gfm) → our render model. Pure and memoized: chat
/// transcripts rebuild rows while scrolling, and the streaming row re-parses
/// at ≤30 fps — only that row, since finished rows hit the cache.
public enum MarkdownDocument {
    private final class Box {
        let blocks: [MarkdownBlock]
        init(_ blocks: [MarkdownBlock]) { self.blocks = blocks }
    }

    private static let cache: NSCache<NSString, Box> = {
        let cache = NSCache<NSString, Box>()
        cache.totalCostLimit = 8 << 20
        return cache
    }()

    public static func parse(_ text: String) -> [MarkdownBlock] {
        let key = text as NSString
        if let hit = cache.object(forKey: key) { return hit.blocks }
        let blocks = Document(parsing: text).children.compactMap(block)
        cache.setObject(Box(blocks), forKey: key, cost: text.utf16.count)
        return blocks
    }

    /// The top-level blocks, each with the 1-based source line it starts
    /// on: a document renderer maps a place in the source (a line a
    /// heading-splitter cut at) to the block drawn from it. Not memoized:
    /// whole documents, rendered once by their owner.
    public static func parseWithLines(_ text: String) -> [MarkdownSourceBlock] {
        Document(parsing: text).children.compactMap { node in
            guard let block = block(node) else { return nil }
            return MarkdownSourceBlock(line: node.range?.lowerBound.line, block: block)
        }
    }

    private static func block(_ node: Markup) -> MarkdownBlock? {
        switch node {
        case let heading as Heading: .heading(level: heading.level, inlines: prose(heading))
        case let paragraph as Paragraph: .paragraph(prose(paragraph))
        case let code as CodeBlock: .code(language: nonEmpty(code.language), code: trimTrailingNewline(code.code))
        case let list as UnorderedList: .list(MarkdownList(ordered: false, start: 1, items: list.listItems.map(item)))
        case let list as OrderedList: .list(MarkdownList(ordered: true, start: Int(list.startIndex), items: list.listItems.map(item)))
        case let quote as BlockQuote: .quote(quote.children.compactMap(block))
        case let table as Markdown.Table: .table(self.table(table))
        case is ThematicBreak: .rule
        case let html as HTMLBlock: .paragraph([.text(html.rawHTML)])
        default: nil
        }
    }

    private static func item(_ item: ListItem) -> MarkdownListItem {
        let task: MarkdownTaskState = switch item.checkbox {
        case .checked: .checked
        case .unchecked: .unchecked
        case .none: .none
        }
        return MarkdownListItem(task: task, blocks: item.children.compactMap(block))
    }

    private static func table(_ table: Markdown.Table) -> MarkdownTable {
        let header = table.head.cells.map { prose($0) }
        let rows = table.body.rows.map { row in Array(row.cells.map { prose($0) }) }
        let alignments: [MarkdownAlignment] = table.columnAlignments.map { alignment in
            switch alignment {
            case .center: .center
            case .right: .trailing
            case .left, .none: .leading
            }
        }
        return MarkdownTable(header: Array(header), rows: Array(rows), alignments: alignments)
    }

    private static func inlines(_ node: Markup) -> [MarkdownInline] {
        node.children.compactMap(inline)
    }

    /// A heading's, paragraph's or table cell's inlines, its plain-text web
    /// addresses as links (`WebAddressLinks`); a link's own text is never
    /// linked again.
    private static func prose(_ node: Markup) -> [MarkdownInline] {
        WebAddressLinks.linked(inlines(node))
    }

    private static func inline(_ node: Markup) -> MarkdownInline? {
        switch node {
        case let text as Markdown.Text: .text(text.string)
        case let emphasis as Emphasis: .emphasis(inlines(emphasis))
        case let strong as Strong: .strong(inlines(strong))
        case let strike as Strikethrough: .strikethrough(inlines(strike))
        case let code as InlineCode: .code(code.code)
        case let link as Markdown.Link: .link(destination: link.destination ?? "", children: inlines(link))
        case let image as Markdown.Image: .link(destination: image.source ?? "", children: inlines(image))
        case is LineBreak: .lineBreak
        case is SoftBreak: .softBreak
        case let html as InlineHTML: .text(html.rawHTML)
        default: nil
        }
    }

    /// `blocks` with every soft break a line break: for text the owner
    /// wrote (a note, an answer, a comment), where one newline is a new
    /// line, as in a GitHub comment. Code blocks and tables have none.
    public static func withLineBreaks(_ blocks: [MarkdownBlock]) -> [MarkdownBlock] {
        blocks.map(lineBroken)
    }

    private static func lineBroken(_ block: MarkdownBlock) -> MarkdownBlock {
        switch block {
        case let .heading(level, inlines): .heading(level: level, inlines: inlines.map(lineBroken))
        case let .paragraph(inlines): .paragraph(inlines.map(lineBroken))
        case let .list(list):
            .list(MarkdownList(ordered: list.ordered, start: list.start, items: list.items.map {
                MarkdownListItem(task: $0.task, blocks: $0.blocks.map(lineBroken))
            }))
        case let .quote(children): .quote(children.map(lineBroken))
        case .code, .table, .rule: block
        }
    }

    private static func lineBroken(_ inline: MarkdownInline) -> MarkdownInline {
        switch inline {
        case .softBreak: .lineBreak
        case let .emphasis(children): .emphasis(children.map(lineBroken))
        case let .strong(children): .strong(children.map(lineBroken))
        case let .strikethrough(children): .strikethrough(children.map(lineBroken))
        case let .link(destination, children): .link(destination: destination, children: children.map(lineBroken))
        case .text, .code, .lineBreak: inline
        }
    }

    private static func nonEmpty(_ value: String?) -> String? {
        guard let value, !value.isEmpty else { return nil }
        return value
    }

    private static func trimTrailingNewline(_ code: String) -> String {
        code.hasSuffix("\n") ? String(code.dropLast()) : code
    }
}

/// Inline model → AttributedString with Foundation presentation intents
/// (SwiftUI `Text` renders them). Link sanitizing is the app's job
/// (`AllowedURLSchemes`), applied by `MarkdownView.inlineText`.
public enum MarkdownInlineRenderer {
    public static func attributed(_ inlines: [MarkdownInline]) -> AttributedString {
        inlines.reduce(into: AttributedString()) { $0 += render($1, intent: [], link: nil) }
    }

    private struct Key: Hashable {
        let inlines: [MarkdownInline]
        let context: AnyHashable
    }

    /// Cost = the text's length, as `MarkdownDocument`'s parse memo; a
    /// streamed row's growing last paragraph adds an entry per delta, so
    /// the limit bounds memory, not the count of rows.
    private static let cache = MarkdownMemo<Key, AttributedString>(totalCostLimit: 4 << 20)

    /// `build(inlines)` memoised by the inline run and `context` (whatever
    /// else the result depends on — the link rules of the surface), beside
    /// `MarkdownDocument.parse`'s memo. Building an `AttributedString` per
    /// paragraph and table cell is the cost of a chat row's body pass; a
    /// LazyVStack row that scrolls back in, or an unchanged row re-rendered,
    /// hits the memo instead (spec 2026-10-24 §5, measured in
    /// `ChatScrollBenchmarkTests`). `build` must be pure.
    public static func memoized(
        _ inlines: [MarkdownInline],
        context: some Hashable & Sendable,
        _ build: ([MarkdownInline]) -> AttributedString
    ) -> AttributedString {
        cache.value(for: Key(inlines: inlines, context: AnyHashable(context)), cost: { $0.characters.count },
                    build: { build(inlines) })
    }

    private static func render(_ inline: MarkdownInline, intent: InlinePresentationIntent, link: URL?) -> AttributedString {
        switch inline {
        case let .text(value): styled(value, intent, link)
        case let .code(value): styled(value, intent.union(.code), link)
        case let .emphasis(children): group(children, intent.union(.emphasized), link)
        case let .strong(children): group(children, intent.union(.stronglyEmphasized), link)
        case let .strikethrough(children): group(children, intent.union(.strikethrough), link)
        case let .link(destination, children): group(children, intent, URL(string: destination))
        case .lineBreak: styled("\n", intent, link)
        case .softBreak: styled(" ", intent, link)
        }
    }

    private static func group(_ children: [MarkdownInline], _ intent: InlinePresentationIntent, _ link: URL?) -> AttributedString {
        children.reduce(into: AttributedString()) { $0 += render($1, intent: intent, link: link) }
    }

    private static func styled(_ value: String, _ intent: InlinePresentationIntent, _ link: URL?) -> AttributedString {
        var out = AttributedString(value)
        if !intent.isEmpty { out.inlinePresentationIntent = intent }
        out.link = link
        return out
    }
}
