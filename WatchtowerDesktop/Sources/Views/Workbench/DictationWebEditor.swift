import AppKit
import SwiftUI
import WebKit

/// The web view of an editor page. The page says whether its focus takes
/// text; the dictation mic then stands in the strip under the web view.
@MainActor
final class DictationWebView: WKWebView {
    /// Posted when anything the mic depends on changed: the page's report,
    /// the file on screen, or the strip.
    static let focusChanged = Notification.Name("DictationWebView.focusChanged")

    /// The page's last report. A new page has reported nothing yet.
    var hasEditableFocus = false {
        didSet { if hasEditableFocus != oldValue { postFocusChanged() } }
    }

    /// Where the mic stands; nil while the editor has no strip.
    weak var strip: NSView? {
        didSet { if strip !== oldValue { postFocusChanged() } }
    }

    /// The buffer on screen: to dictation each one is another field.
    var bufferID: String? {
        didSet { if bufferID != oldValue { postFocusChanged() } }
    }

    /// The UTF-16 length of the buffer on screen.
    var textLength: () -> Int = { 0 }

    /// Who hears the page's posts: the editor that shows it now. The handler
    /// itself lives as long as the page, so no editor's end can take it from the next one.
    var messageTarget: (any WKScriptMessageHandler)? {
        get { messages.target }
        set { messages.target = newValue }
    }

    private let messages = WeakMessageHandler()

    /// For the app's editor page, served by `CodeEditorSchemeHandler`.
    static func editorPage() -> DictationWebView {
        let config = WKWebViewConfiguration()
        config.setURLSchemeHandler(CodeEditorSchemeHandler.shared, forURLScheme: CodeEditorSchemeHandler.scheme)
        let webView = DictationWebView(frame: .zero, configuration: config)
        config.userContentController.add(webView.messages, name: "wt")
        // No white flash before Monaco paints its (dark) background.
        webView.setValue(false, forKey: "drawsBackground")
        return webView
    }

    /// The page sent an edit into the buffer on screen.
    func textChanged() {
        NotificationCenter.default.post(name: NSText.didChangeNotification, object: self)
    }

    private func postFocusChanged() {
        NotificationCenter.default.post(name: Self.focusChanged, object: self)
    }
}

/// An editor page and, while the user may type in it, the mic's strip under it.
struct DictationWebEditor<Editor: View>: View {
    let showsStrip: Bool
    /// The editor, made with the web view it must show.
    @ViewBuilder let editor: (DictationWebView) -> Editor
    @State private var page = DictationEditorPage()

    var body: some View {
        VStack(spacing: 0) {
            editor(page.webView)
            if showsStrip { DictationStrip(webView: page.webView) }
        }
    }
}

/// Makes the web view once: SwiftUI builds the state's first value again with every new view value.
@MainActor
private final class DictationEditorPage {
    lazy var webView = DictationWebView.editorPage()
}

/// The row under a web editor that the mic stands in, so it never covers
/// code. It is there as long as the editor is editable, so nothing jumps on
/// focus. Not to be confused with ChatUI's `DictationMicStrip`, which lies
/// over the room a native text field keeps free and passes clicks to its text.
struct DictationStrip: NSViewRepresentable {
    static let height: CGFloat = 30

    let webView: DictationWebView

    func makeNSView(context: Context) -> DictationStripView { DictationStripView(webView: webView) }

    func updateNSView(_ strip: DictationStripView, context: Context) {}

    func sizeThatFits(_ proposal: ProposedViewSize, nsView: DictationStripView, context: Context) -> CGSize? {
        CGSize(width: proposal.width ?? 0, height: Self.height)
    }
}

/// It is its web view's strip while it is in a window.
final class DictationStripView: NSView {
    private weak var webView: DictationWebView?

    init(webView: DictationWebView) {
        self.webView = webView
        super.init(frame: .zero)
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) is not supported")
    }

    /// The text background, as the page above it.
    override func draw(_ dirtyRect: NSRect) {
        NSColor.textBackgroundColor.setFill()
        dirtyRect.fill()
    }

    override func viewDidMoveToWindow() {
        super.viewDidMoveToWindow()
        if window != nil {
            webView?.strip = self
        } else if webView?.strip === self {
            webView?.strip = nil
        }
    }
}
