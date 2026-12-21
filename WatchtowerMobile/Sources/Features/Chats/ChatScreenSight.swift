import ChatUI
import SwiftUI
import UIKit

/// The names the phone's kept chats have in their hub's store of reading places.
enum ChatReadingPlaceKey {
    /// A stored conversation, whichever screen shows it.
    static func conversation(_ id: Int64) -> String { "chat:\(id)" }
    static func session(_ id: Int64) -> String { "session:\(id)" }
}

/// Tells its content whether the reader can see it: the scene is active and no other screen covers this one (a push,
/// another tab, a full-screen cover; a sheet leaves the feed's top in view).
struct ChatScreenSight<Content: View>: View {
    @ViewBuilder let content: (Bool) -> Content
    @Environment(\.scenePhase) private var scenePhase
    @State private var isCovered = false

    var body: some View {
        content(RootTabView.isActive(in: scenePhase) && !isCovered)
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
