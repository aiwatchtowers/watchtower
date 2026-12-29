import Foundation

/// A section of the guide (`docs/guide/`) that answers a question about a screen.
package struct GuideSection: Equatable, Sendable {
    /// The page's path in `docs/guide/` ("features/home.md").
    package let path: String
    /// The heading's anchor; nil is the page itself.
    package let anchor: String?

    package init(path: String, anchor: String? = nil) {
        self.path = path
        self.anchor = anchor
    }

    /// The section in the browser, in the guide of this build.
    package var url: URL { GuideLinks.url(path: path, anchor: anchor) }
}
