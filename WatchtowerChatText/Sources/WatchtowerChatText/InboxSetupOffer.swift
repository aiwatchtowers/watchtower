import Foundation

/// The Set Up Inbox links of a chat answer (spec
/// 2026-12-31-chat-inbox-setup-button): the Mac draws each as a button on a
/// line of its own, the iPhone as a line that sends the owner to the Mac.
public enum InboxSetupOffer {
    public enum Piece: Hashable, Sendable {
        case blocks([MarkdownBlock])
        case button(URL)
    }

    /// The button's one name: the model's label is never drawn on it.
    public static let buttonTitle = "Set Up Inbox"
    /// The iPhone has no setup screen.
    public static let phoneLine = "Set up the Inbox on your Mac"

    /// The answer around its buttons; nil when it has none. A paragraph or a
    /// heading that is only the link becomes the button. Inside anything else
    /// the label stays, plain (no link gate lets this link through), and the
    /// button stands under the block. The same link twice is one button, at
    /// its last place.
    public static func pieces(in text: String) -> [Piece]? {
        guard text.contains(NavLink.inboxSetupHost) else { return nil }
        var seen: Set<URL> = []
        var reversed: [Piece] = []
        var blocks: [MarkdownBlock] = []
        func flush() {
            guard !blocks.isEmpty else { return }
            reversed.append(.blocks(blocks.reversed()))
            blocks = []
        }
        for block in MarkdownDocument.parse(text).reversed() {
            let found = links(in: block)
            let new = found.reversed().filter { seen.insert($0).inserted }
            if !new.isEmpty {
                flush()
                reversed += new.map(Piece.button)
            }
            if found.isEmpty || !isOnlyLinks(block) { blocks.append(block) }
        }
        flush()
        return seen.isEmpty ? nil : reversed.reversed()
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

    /// A model may leave letters of its language as they are beside "%20".
    /// `URL(string:)` would then encode every "%" once more, so they are
    /// encoded here first.
    private static func setupURL(_ destination: String) -> URL? {
        guard let encoded = destination.addingPercentEncoding(withAllowedCharacters: ascii),
              let url = URL(string: encoded), NavLink.inboxSetupWords(from: url) != nil else { return nil }
        return url
    }

    private static let ascii = CharacterSet(charactersIn: "\0"..."\u{7F}")
}
