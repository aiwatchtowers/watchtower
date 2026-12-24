#if os(macOS)
import AppKit
import SwiftUI
import WatchtowerChatText
import WatchtowerDesign

/// What one chip's popover shows and does (#2833 §4.5, D2): a pasted text's size, a preview and Expand to text, Copy,
/// Remove and, over the limit, Attach as file; a link's full address and Open, Expand to text, Remove. The text view
/// builds it with its own actions, so the popover itself only calls closures.
struct ComposerChipPopoverContent {
    enum Kind: Equatable {
        case text
        case link
    }

    let kind: Kind
    let number: Int
    let payload: String
    var expand: () -> Void
    /// false: Expand would change what is sent (a Workchat text holding another token's label), so none is offered.
    var canExpand = true
    var remove: () -> Void
    /// Text only.
    var copy: (() -> Void)?
    /// Links only: the chat's injected opener.
    var open: (() -> Void)?
    /// Text only, while the message is over the limit and the field takes files.
    var attach: (() -> Void)?
    /// A popover the pointer opened (a link's hover): the pointer left it.
    var pointerLeft: (() -> Void)?

    var title: String {
        kind == .link ? "Link #\(number)" : "Pasted text #\(number)"
    }

    /// "240 lines · 18 430 characters" (the mockup's grouping: a narrow no-break space).
    var sizeLine: String {
        let lines = PasteTokens.lineCount(payload)
        return "\(Self.grouped(lines)) \(lines == 1 ? "line" : "lines") · \(Self.grouped(payload.count)) characters"
    }

    static func grouped(_ value: Int) -> String {
        let digits = Array(String(value))
        var out = ""
        for (index, digit) in digits.enumerated() {
            if index > 0, (digits.count - index).isMultiple(of: 3) { out.append("\u{202F}") }
            out.append(digit)
        }
        return out
    }
}

/// The chip popover's body: wider than a picker (D14), the preview monospaced and scrolling up to 240 pt.
struct ComposerChipPopover: View {
    let content: ComposerChipPopoverContent

    @Environment(\.chatUIStyle) private var style

    static let width: CGFloat = 420
    static let previewMaxHeight: CGFloat = 240

    var body: some View {
        style.chipPopoverSurface(AnyView(
            VStack(alignment: .leading, spacing: Spacing.regular) {
                header
                preview
                actions
            }
            .padding(Spacing.medium)
            .frame(width: Self.width, alignment: .leading)
            .onHover { inside in if !inside { content.pointerLeft?() } }
        ))
    }

    private var header: some View {
        HStack {
            Text(content.title)
            Spacer()
            if content.kind == .text {
                Text(content.sizeLine)
            }
        }
        .font(.caption)
        .foregroundStyle(.secondary)
    }

    @ViewBuilder private var preview: some View {
        switch content.kind {
        case .link:
            // The whole address, however long: it scrolls past the preview's height.
            ScrollView {
                Text(content.payload)
                    .font(.caption.monospaced())
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .textSelection(.enabled)
            }
            .frame(maxHeight: Self.previewMaxHeight)
            .fixedSize(horizontal: false, vertical: true)
            .accessibilityIdentifier("chat.composer.chip.address")
        case .text:
            ScrollView {
                Text(content.payload)
                    .font(.caption.monospaced())
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .textSelection(.enabled)
                    .padding(Spacing.regular)
            }
            .frame(maxHeight: Self.previewMaxHeight)
            .fixedSize(horizontal: false, vertical: true)
            .background(Fill.rest, in: RoundedRectangle(cornerRadius: Radius.control))
            .accessibilityIdentifier("chat.composer.chip.preview")
        }
    }

    private var actions: some View {
        HStack(spacing: Spacing.regular) {
            if content.kind == .link, let open = content.open {
                style.secondaryButton("Open", action: open)
                style.secondaryButton("Expand to text", action: content.expand)
            } else if content.canExpand {
                style.primaryButton("Expand to text", action: content.expand)
            }
            if let copy = content.copy {
                style.secondaryButton("Copy", action: copy)
            }
            style.secondaryButton("Remove", action: content.remove)
            if let attach = content.attach {
                style.secondaryButton("Attach as file", action: attach)
            }
        }
    }
}

/// Shows a chip's popover under its pill. One at a time: a new one replaces the one open.
@MainActor
final class ComposerChipPopoverHost: NSObject, NSPopoverDelegate {
    private var popover: NSPopover?
    /// The popover closed, however (an action, a click outside, Escape, a new one).
    var onClose: (() -> Void)?

    var isShown: Bool { popover?.isShown == true }

    /// Whether screen point `point` is on the popover up (its window, arrow included).
    func contains(screenPoint point: NSPoint) -> Bool {
        guard let window = popover?.contentViewController?.view.window, popover?.isShown == true else { return false }
        return window.frame.insetBy(dx: -2, dy: -2).contains(point)
    }

    func show(_ content: ComposerChipPopoverContent, at rect: NSRect, of view: NSView, style: any ChatUIStyle) {
        dismiss()
        let popover = NSPopover()
        popover.behavior = .transient
        popover.animates = false
        let root = ComposerChipPopover(content: content).environment(\.chatUIStyle, style)
        popover.contentViewController = NSHostingController(rootView: root)
        popover.delegate = self
        popover.show(relativeTo: rect, of: view, preferredEdge: .maxY)
        self.popover = popover
    }

    func close() {
        guard popover != nil else { return }
        dismiss()
        onClose?()
    }

    /// Closes the one open without telling `onClose` (a new one replaces it).
    private func dismiss() {
        let open = popover
        popover = nil
        open?.delegate = nil
        open?.close()
    }

    /// Closed by AppKit (a click outside, Escape).
    func popoverDidClose(_ notification: Notification) {
        guard let closed = notification.object as? NSPopover, closed === popover else { return }
        popover = nil
        onClose?()
    }
}
#endif
