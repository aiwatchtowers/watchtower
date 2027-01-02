#if os(iOS)
import SwiftUI
import UIKit
import UniformTypeIdentifiers
import WatchtowerChatText

/// The phone's text view that takes a pasted image the iOS way (the phone twin of the Mac's `PastingTextView`): the
/// edit menu offers Paste when the pasteboard has an image or text — `hasImages`/`hasStrings` read no content, so no
/// paste prompt. Paste follows the Mac's rule (`PasteClassifier`): text wins over an image unless it is blank or only
/// a link; an image paste hands each image's bytes to `onPasteImages` and inserts no text.
public class PastingUITextView: UITextView {
    /// The general pasteboard; tests set a named one.
    public var pasteboard: UIPasteboard = .general
    /// Nil: images are not taken, Paste pastes text only.
    public var onPasteImages: (([Data]) -> Void)?
    public var placeholder = "" {
        didSet {
            placeholderLabel.text = placeholder
            accessibilityLabel = placeholder
        }
    }

    private let placeholderLabel = UILabel()
    /// The image types kept as they are; any other image (TIFF, BMP…) is decoded and sent as PNG.
    private static let imageTypes = [UTType.png, .jpeg, .gif, .webP, .heic].map(\.identifier)

    override public init(frame: CGRect, textContainer: NSTextContainer?) {
        super.init(frame: frame, textContainer: textContainer)
        font = .preferredFont(forTextStyle: .body)
        adjustsFontForContentSizeCategory = true
        backgroundColor = .clear
        textContainerInset = .zero
        self.textContainer.lineFragmentPadding = 0
        placeholderLabel.font = font
        placeholderLabel.adjustsFontForContentSizeCategory = true
        placeholderLabel.textColor = .placeholderText
        addSubview(placeholderLabel)
        NotificationCenter.default.addObserver(self, selector: #selector(textEdited), name: UITextView.textDidChangeNotification,
                                               object: self)
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) { fatalError("init(coder:) is not used") }

    override public var text: String! {
        didSet { textEdited() }
    }

    override public func layoutSubviews() {
        super.layoutSubviews()
        placeholderLabel.frame = CGRect(x: 0, y: 0, width: bounds.width, height: font?.lineHeight ?? 0)
        fitScrolling()
    }

    /// The text or the size changed since the last `fitScrolling`.
    private var scrollingIsStale = true
    private var fittedSize: CGSize = .zero

    /// Scrolls only a text taller than the view, and brings the caret into view after an edit or a resize. It reads the
    /// size the view has, not a size SwiftUI proposed. A layout pass of a scroll changes neither text nor size, so the
    /// owner's own scroll stays where it is.
    private func fitScrolling() {
        guard scrollingIsStale || bounds.size != fittedSize, bounds.width > 0, bounds.height > 0 else { return }
        scrollingIsStale = false
        fittedSize = bounds.size
        let needed = sizeThatFits(CGSize(width: bounds.width, height: .greatestFiniteMagnitude)).height
        let scrolls = needed > bounds.height + 0.5
        if isScrollEnabled != scrolls { isScrollEnabled = scrolls }
        guard scrolls else {
            if contentOffset != .zero { contentOffset = .zero }
            return
        }
        guard let caret = selectedTextRange?.end else { return }
        let rect = caretRect(for: caret)
        guard !rect.isNull, !rect.isInfinite else { return }
        let lowest = max(0, needed - bounds.height)
        var top = contentOffset.y
        if rect.maxY > top + bounds.height { top = rect.maxY - bounds.height }
        if rect.minY < top { top = rect.minY }
        top = min(max(top, 0), lowest)
        if abs(top - contentOffset.y) > 0.5 { setContentOffset(CGPoint(x: 0, y: top), animated: false) }
    }

    /// The text changed: the placeholder shows only over an empty one, and the next layout fits the scrolling. An edit
    /// of the text storage posts no change notification, so whoever makes one calls this.
    @objc func textEdited() {
        placeholderLabel.isHidden = !text.isEmpty
        scrollingIsStale = true
        setNeedsLayout()
    }

    /// One line as this view lays it out: taller than `font.lineHeight`, which cut the last allowed line.
    var laidOutLineHeight: CGFloat {
        let font = font ?? .preferredFont(forTextStyle: .body)
        if let measuredLine, measuredLine.font == font { return measuredLine.height }
        let probe = UITextView()
        probe.font = font
        probe.textContainerInset = .zero
        probe.text = "x"
        let height = probe.sizeThatFits(CGSize(width: CGFloat.greatestFiniteMagnitude, height: .greatestFiniteMagnitude)).height
        measuredLine = (font, height)
        return height
    }

    private var measuredLine: (font: UIFont, height: CGFloat)?

    override public func canPerformAction(_ action: Selector, withSender sender: Any?) -> Bool {
        guard action == #selector(paste(_:)) else { return super.canPerformAction(action, withSender: sender) }
        return isEditable && ((onPasteImages != nil && pasteboard.hasImages) || pasteboard.hasStrings)
    }

    override public func paste(_ sender: Any?) {
        let text = pasteboard.string
        let types = pasteboard.types(forItemSet: nil)?.flatMap { $0 } ?? []
        if let onPasteImages, PasteClassifier.classify(types: types, fileURLs: [], text: text) == .attachImage {
            let images = pastedImages()
            if !images.isEmpty { return onPasteImages(images) }
        }
        if let text { insertPastedText(text) }
    }

    /// Inserts a pasted text (no image won): as it is here; the composer's view turns a long one into a chip.
    func insertPastedText(_ text: String) {
        insertText(text)
    }

    /// Each pasteboard item's image bytes: a known type's data as stored, any other image decoded and sent as PNG.
    /// Read as data (`items` hands images back decoded, which would re-encode them).
    private func pastedImages() -> [Data] {
        let items = pasteboard.types(forItemSet: nil) ?? []
        return items.enumerated().compactMap { index, types in
            let data = { (type: String) in self.pasteboard.data(forPasteboardType: type, inItemSet: IndexSet(integer: index))?.first }
            if let type = Self.imageTypes.first(where: types.contains), let stored = data(type) { return stored }
            guard let type = types.first(where: PasteClassifier.isImageType), let other = data(type) else { return nil }
            return UIImage(data: other)?.pngData()
        }
    }
}

/// `PastingUITextView` in SwiftUI: grows with its text between `lineLimit` lines (and at least `minHeight`), reports
/// the text and the caret's UTF-16 offset on each edit or caret move (the `@`/`/` picker reads the query before it).
/// Return adds a line.
public struct PastingTextField: UIViewRepresentable {
    @Binding var text: String
    let placeholder: String
    var lineLimit: ClosedRange<Int>
    var minHeight: CGFloat
    var onPasteImages: (([Data]) -> Void)?
    var onCursorChange: ((String, Int) -> Void)?

    public init(
        text: Binding<String>,
        placeholder: String,
        lineLimit: ClosedRange<Int> = 1...6,
        minHeight: CGFloat = 0,
        onPasteImages: (([Data]) -> Void)? = nil,
        onCursorChange: ((String, Int) -> Void)? = nil
    ) {
        _text = text
        self.placeholder = placeholder
        self.lineLimit = lineLimit
        self.minHeight = minHeight
        self.onPasteImages = onPasteImages
        self.onCursorChange = onCursorChange
    }

    public func makeCoordinator() -> Coordinator { Coordinator(self) }

    public func makeUIView(context: Context) -> PastingUITextView {
        let view = PastingUITextView()
        view.delegate = context.coordinator
        view.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)
        return view
    }

    public func updateUIView(_ view: PastingUITextView, context: Context) {
        context.coordinator.parent = self
        view.placeholder = placeholder
        view.onPasteImages = onPasteImages
        if view.isEditable != context.environment.isEnabled { view.isEditable = context.environment.isEnabled }
        guard view.text != text else { return }
        context.coordinator.isUpdating = true
        let caret = Self.setText(text, in: view)
        context.coordinator.isUpdating = false
        let text = text
        Task { @MainActor in onCursorChange?(text, caret) }
    }

    /// Sets a text that came from outside (a send clears it, the picker completes a name) and moves the owner's caret
    /// with it: an edit before the caret (the picker's, a dropped sent prefix) keeps the text after the caret after it,
    /// one behind the caret leaves it, one around it puts it at the end of the new part. Returns that UTF-16 offset.
    public static func setText(_ text: String, in view: UITextView) -> Int {
        let caret = view.selectedRange.location
        let old = Array((view.text ?? "").utf16)
        let new = Array(text.utf16)
        var prefix = 0
        while prefix < min(old.count, new.count), old[prefix] == new[prefix] { prefix += 1 }
        var suffix = 0
        while suffix < min(old.count, new.count) - prefix, old[old.count - 1 - suffix] == new[new.count - 1 - suffix] {
            suffix += 1
        }
        let tail = old[caret...]
        let moved = new.count >= tail.count && new.suffix(tail.count) == tail ? new.count - tail.count
            : caret <= prefix ? caret
            : new.count - suffix
        view.text = text
        view.selectedRange = NSRange(location: moved, length: 0)
        return moved
    }

    public func sizeThatFits(_ proposal: ProposedViewSize, uiView view: PastingUITextView, context: Context) -> CGSize? {
        Self.fittingSize(proposal, view: view, lines: lineLimit, minHeight: minHeight)
    }

    /// The height for `view`'s text between `lines` lines (and at least `minHeight`); past the top the view scrolls
    /// (`PastingUITextView.fitScrolling`). Only measures: SwiftUI also asks about widths it never gives.
    static func fittingSize(
        _ proposal: ProposedViewSize,
        view: PastingUITextView,
        lines: ClosedRange<Int>,
        minHeight: CGFloat
    ) -> CGSize? {
        guard let width = proposal.width, width > 0 else { return nil }
        let line = view.laidOutLineHeight
        let low = max(minHeight, (line * CGFloat(lines.lowerBound)).rounded(.up))
        let high = max(low, (line * CGFloat(lines.upperBound)).rounded(.up))
        let fitted = view.sizeThatFits(CGSize(width: width, height: .greatestFiniteMagnitude)).height
        return CGSize(width: width, height: min(max(fitted, low), high))
    }

    public final class Coordinator: NSObject, UITextViewDelegate {
        var parent: PastingTextField
        var isUpdating = false

        init(_ parent: PastingTextField) {
            self.parent = parent
        }

        public func textViewDidChange(_ textView: UITextView) {
            parent.text = textView.text
            report(textView)
        }

        public func textViewDidChangeSelection(_ textView: UITextView) {
            guard !isUpdating else { return }
            report(textView)
        }

        private func report(_ textView: UITextView) {
            parent.onCursorChange?(textView.text, textView.selectedRange.location)
        }
    }
}
#endif
