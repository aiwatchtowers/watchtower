#if os(macOS)
import SwiftUI

extension View {
    /// The Mac quotes from a selection in the feed (`ChatSelectionQuote`): no sheet.
    func chatPassageSheet(text: Binding<String?>, onQuote: @escaping (String) -> Void) -> some View { self }
}
#endif
