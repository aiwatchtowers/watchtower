#if os(iOS)
import SwiftUI

extension View {
    /// The passage picker over the screen while `text` is set; the picked passage goes to `onQuote`. The sheet keeps the
    /// text it opened with.
    func chatPassageSheet(text: Binding<String?>, onQuote: @escaping (String) -> Void) -> some View {
        sheet(item: Binding(get: { text.wrappedValue.map(ChatPassage.init) }, set: { text.wrappedValue = $0?.text })) {
            PassagePickerSheet(text: $0.text, pick: onQuote)
        }
    }
}

private struct ChatPassage: Identifiable {
    let text: String
    var id: String { text }
}
#endif
