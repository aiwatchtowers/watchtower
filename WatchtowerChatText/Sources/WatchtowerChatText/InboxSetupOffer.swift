import Foundation

/// The Set Up Inbox link of a chat answer (spec
/// 2026-12-31-chat-inbox-setup-button): the Mac draws it as a button on a
/// line of its own, the iPhone as a line that sends the owner to the Mac.
public struct InboxSetupOffer: Hashable, Sendable {
    /// The button's one name: the model's label is never drawn on it.
    public static let buttonTitle = "Set Up Inbox"
    /// The iPhone has no setup screen.
    public static let phoneLine = "Set up the Inbox on your Mac"

    /// The answer's blocks above and below the button.
    public let before: [MarkdownBlock]
    public let url: URL
    public let after: [MarkdownBlock]

    /// Nil for an answer without the link. One answer has one button, for its
    /// last link: a paragraph or a heading that is only the link becomes the
    /// button, any other block stays above it. No link gate lets this link
    /// through, so a label left in the text is plain.
    public init?(answer text: String) {
        guard text.contains(NavLink.inboxSetupHost) else { return nil }
        let blocks = MarkdownDocument.parse(text)
        guard let index = blocks.lastIndex(where: { !Self.links(in: $0).isEmpty }),
              let url = Self.links(in: blocks[index]).last else { return nil }
        self.url = url
        let isTheLinkAlone = Self.links(in: blocks[index]).count == 1 && Self.isOnlyLinks(blocks[index])
        before = Array(isTheLinkAlone ? blocks[..<index] : blocks[...index])
        after = Array(blocks[(index + 1)...])
    }

    private static func isOnlyLinks(_ block: MarkdownBlock) -> Bool {
        switch block {
        case let .paragraph(inlines), let .heading(_, inlines): inlines.allSatisfy(isOnlyLinks)
        case .code, .list, .quote, .table, .rule: false
        }
    }

    private static func isOnlyLinks(_ inline: MarkdownInline) -> Bool {
        switch inline {
        case let .text(text): text.allSatisfy(\.isWhitespace)
        case let .emphasis(children), let .strong(children), let .strikethrough(children): children.allSatisfy(isOnlyLinks)
        case let .link(destination, _): setupURL(destination) != nil
        case .lineBreak, .softBreak: true
        case .code: false
        }
    }

    private static func links(in block: MarkdownBlock) -> [URL] {
        switch block {
        case let .paragraph(inlines), let .heading(_, inlines): inlines.flatMap(links)
        case let .list(list): list.items.flatMap { $0.blocks.flatMap(links) }
        case let .quote(children): children.flatMap(links)
        case let .table(table): (table.header + table.rows.flatMap { $0 }).flatMap { $0.flatMap(links) }
        case .code, .rule: []
        }
    }

    private static func links(in inline: MarkdownInline) -> [URL] {
        switch inline {
        case let .emphasis(children), let .strong(children), let .strikethrough(children): children.flatMap(links)
        case let .link(destination, _): setupURL(destination).map { [$0] } ?? []
        case .text, .code, .lineBreak, .softBreak: []
        }
    }

    /// A model may leave a letter, a quote or a lone "%" as it is beside
    /// "%20". `URL(string:)` would then encode every "%" once more, so what a
    /// query cannot hold is encoded here first, a channel's "#" included.
    private static func setupURL(_ destination: String) -> URL? {
        let percents = destination.replacingOccurrences(of: "%(?![0-9A-Fa-f]{2})", with: "%25", options: .regularExpression)
        guard let encoded = percents.addingPercentEncoding(withAllowedCharacters: kept),
              let url = URL(string: encoded), NavLink.inboxSetupWords(from: url) != nil else { return nil }
        return url
    }

    private static let kept = CharacterSet.urlQueryAllowed.union(CharacterSet(charactersIn: "%"))
}
