#if os(iOS)
import SwiftUI
import UIKit
import UniformTypeIdentifiers

/// The phone's text view that takes a pasted image the iOS way (the phone twin of the Mac's `PastingTextView`): the
/// edit menu offers Paste when the pasteboard has an image or text — `hasImages`/`hasStrings` read no content, so no
/// paste prompt — and Paste with an image hands each image's bytes to `onPasteImages` and inserts no text. A text
/// paste stays the system's.
public final class PastingUITextView: UITextView {
    /// The general pasteboard; tests set a named one.
    public var pasteboard: UIPasteboard = .general
    /// Nil: images are not taken, Paste pastes text only.
    public var onPasteImages: (([Data]) -> Void)?
    public var placeholder = "" {
        didSet { placeholderLabel.text = placeholder }
    }

    private let placeholderLabel = UILabel()
    /// The image types kept as they are; any other image is sent as PNG.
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
        NotificationCenter.default.addObserver(self, selector: #selector(textChanged), name: UITextView.textDidChangeNotification,
                                               object: self)
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) { fatalError("init(coder:) is not used") }

    override public var text: String! {
        didSet { textChanged() }
    }

    override public func layoutSubviews() {
        super.layoutSubviews()
        placeholderLabel.frame = CGRect(x: 0, y: 0, width: bounds.width, height: font?.lineHeight ?? 0)
    }

    @objc private func textChanged() {
        placeholderLabel.isHidden = !text.isEmpty
    }

    override public func canPerformAction(_ action: Selector, withSender sender: Any?) -> Bool {
        guard action == #selector(paste(_:)) else { return super.canPerformAction(action, withSender: sender) }
        return isEditable && ((onPasteImages != nil && pasteboard.hasImages) || pasteboard.hasStrings)
    }

    override public func paste(_ sender: Any?) {
        if let onPasteImages, pasteboard.hasImages {
            let images = pastedImages()
            if !images.isEmpty { return onPasteImages(images) }
        }
        guard pasteboard !== UIPasteboard.general else { return super.paste(sender) }
        // The system's paste reads only the general pasteboard; a named one (tests) is inserted as plain text.
        if let string = pasteboard.string { insertText(string) }
    }

    /// Each pasteboard item's image bytes: a known type's data as stored, otherwise the image as PNG.
    private func pastedImages() -> [Data] {
        pasteboard.items.compactMap { item in
            for type in Self.imageTypes {
                if let data = item[type] as? Data { return data }
                if let image = item[type] as? UIImage { return image.pngData() }
            }
            return item.values.lazy.compactMap { $0 as? UIImage }.first?.pngData()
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
        guard view.text != text else { return }
        // A text set from outside (a send clears it, the picker completes a name): the caret goes to its end.
        context.coordinator.isUpdating = true
        view.text = text
        context.coordinator.isUpdating = false
        let text = text
        Task { @MainActor in onCursorChange?(text, text.utf16.count) }
    }

    public func sizeThatFits(_ proposal: ProposedViewSize, uiView view: PastingUITextView, context: Context) -> CGSize? {
        guard let width = proposal.width, width > 0 else { return nil }
        let line = view.font?.lineHeight ?? UIFont.preferredFont(forTextStyle: .body).lineHeight
        let low = max(minHeight, (line * CGFloat(lineLimit.lowerBound)).rounded(.up))
        let high = max(low, (line * CGFloat(lineLimit.upperBound)).rounded(.up))
        let fitted = view.sizeThatFits(CGSize(width: width, height: .greatestFiniteMagnitude)).height
        view.isScrollEnabled = fitted > high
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
