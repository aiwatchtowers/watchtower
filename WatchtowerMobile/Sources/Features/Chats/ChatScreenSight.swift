import ChatUI
import SwiftUI
import UIKit

/// The names the phone's kept chats have in their hub's store of reading places.
enum ChatReadingPlaceKey {
    /// A stored conversation, whichever screen shows it.
    static func conversation(_ id: Int64) -> String { "chat:\(id)" }
    static func session(_ id: Int64) -> String { "session:\(id)" }
}

/// The sheets over a chat that hide its text. UIKit reports no cover for a sheet, so the view that presents
/// one says so (`coversChat`).
@MainActor
@Observable
final class ChatCover {
    private var sheets: Set<UUID> = []
    var isUp: Bool { !sheets.isEmpty }

    func mark(_ sheet: UUID, isUp: Bool) {
        if isUp { sheets.insert(sheet) } else { sheets.remove(sheet) }
    }
}

/// One `ChatCover` for a screen and what is in it: the outermost scope's.
private struct ChatCoverScope: ViewModifier {
    @Environment(ChatCover.self) private var outer: ChatCover?
    @State private var own = ChatCover()

    func body(content: Content) -> some View { content.environment(outer ?? own) }
}

/// The marks come while the chat under the sheet still has its rows.
private struct ChatCoverMark: ViewModifier {
    let isCovering: Bool
    @Environment(ChatCover.self) private var cover: ChatCover?
    @State private var id = UUID()

    func body(content: Content) -> some View {
        content
            .onAppear { cover?.mark(id, isUp: isCovering) }
            .onChange(of: isCovering) { _, isCovering in cover?.mark(id, isUp: isCovering) }
            .onDisappear { cover?.mark(id, isUp: false) }
    }
}

extension View {
    /// Around a screen with a chat, outside its `.sheet` and `.coversChat` modifiers.
    func chatCoverScope() -> some View { modifier(ChatCoverScope()) }

    /// On the view that presents a sheet or a system picker, while it is up: it hides the text of the chat under it.
    /// Not on the sheet's content, which a full-screen cover (the camera) takes off screen with the sheet still up. Only
    /// a sheet of two heights marks its content, by its height, and opens no such cover: at its medium height it leaves
    /// the text in view.
    func coversChat(while isCovering: Bool) -> some View { modifier(ChatCoverMark(isCovering: isCovering)) }
}

extension EnvironmentValues {
    /// The cover of a tab's typed sheets (`tabSheetHost`): a sheet there sits above the columns, outside every screen's
    /// `chatCoverScope`, so its marks go here, and every chat on the tab reads it beside its own.
    @Entry var tabSheetCover: ChatCover?
}

/// Tells its content whether the reader can see it: the scene is active, and neither another screen (a push, another
/// tab, a full-screen cover) nor a sheet marked `coversChat` covers this one.
struct ChatScreenSight<Content: View>: View {
    @ViewBuilder let content: (Bool) -> Content
    @Environment(\.scenePhase) private var scenePhase
    @Environment(ChatCover.self) private var cover: ChatCover?
    @Environment(\.tabSheetCover) private var sheetCover
    @State private var isCovered = false

    var body: some View {
        content(RootTabView.isActive(in: scenePhase) && !isCovered && cover?.isUp != true && sheetCover?.isUp != true)
            .background(ChatCoverWatcher { if isCovered != $0 { isCovered = $0 } })
    }
}

/// UIKit says that a screen is about to be covered while its feed still has its rows. SwiftUI's `onDisappear` comes
/// after they are gone, too late to read the reader's place.
private struct ChatCoverWatcher: UIViewControllerRepresentable {
    let onChange: (Bool) -> Void

    final class Controller: UIViewController {
        var onChange: ((Bool) -> Void)?

        override func viewWillAppear(_ animated: Bool) {
            super.viewWillAppear(animated)
            onChange?(false)
        }

        override func viewWillDisappear(_ animated: Bool) {
            super.viewWillDisappear(animated)
            // Taken out of the tree, not covered.
            if !isMovingFromParent { onChange?(true) }
        }
    }

    func makeUIViewController(context: Context) -> Controller {
        let controller = Controller()
        controller.view.isUserInteractionEnabled = false
        controller.view.backgroundColor = .clear
        return controller
    }

    func updateUIViewController(_ controller: Controller, context: Context) {
        controller.onChange = onChange
    }
}
