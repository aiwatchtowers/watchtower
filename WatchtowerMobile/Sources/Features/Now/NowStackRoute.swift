import SwiftUI
import WatchtowerKit

/// A screen Now's stack pushed, now pushed on the Inbox stack (three tabs spec §2): the Not delivered list, the next
/// meeting's event (and its recap, Open recap), an ask, a session, a session's chat and a board target.
enum NowStackScreen: Equatable {
    case notDelivered
    /// The next-meeting row's event id.
    case event(String)
    case calendar(CalendarRoute)
    case ask(Int64)
    case session(Int64)
    case sessionChat(SessionChatRoute)
    case boardTarget(Int64)

    /// The pushed screen's accessibility identifier, on its root: which screen a push drew, for the hosted tests.
    var screenID: String {
        switch self {
        case .notDelivered: "screen.notDelivered"
        case .event, .calendar(.event): "screen.event"
        case .calendar(.recordings): "screen.recordings"
        case .calendar(.recap): "screen.recap"
        case .ask: "screen.ask"
        case .session: "screen.session"
        case .sessionChat: "screen.sessionChat"
        case .boardTarget: "screen.boardTarget"
        }
    }

    /// The screen a pushed value opens; nil for the Inbox's own routes (a folder, a card, a row) and anything else.
    static func resolve(_ route: AnyHashable) -> Self? {
        switch route.base {
        case let route as InboxRoute: route == .notDelivered ? .notDelivered : nil
        case let id as String: .event(id)
        case let route as CalendarRoute: .calendar(route)
        case let route as AskRoute: .ask(route.id)
        case let route as SessionRoute: .session(route.id)
        case let route as SessionChatRoute: .sessionChat(route)
        case let route as BoardTargetRoute: .boardTarget(route.id)
        default: nil
        }
    }
}

/// One `NowStackScreen` drawn.
struct NowStackDestination: View {
    @Environment(AppEnvironment.self) private var env
    let screen: NowStackScreen
    let replica: WorkbenchReplicaModel

    var body: some View {
        screenView.accessibilityIdentifier(screen.screenID)
    }

    @ViewBuilder private var screenView: some View {
        switch screen {
        case .notDelivered:
            NotDeliveredView()
        case let .event(id), let .calendar(.event(id)):
            EventDetailView(eventID: id)
        case .calendar(.recordings):
            RecordingsListView()
        case let .calendar(.recap(id)):
            RecapView(transcriptID: id)
        case let .ask(id):
            AskView(replica: replica, drafts: env.askDrafts, answerer: env.askAnswerer, askID: id)
        case let .session(id):
            // A permission request's row opens its session (#517).
            WorkchatView(replica: replica, sessionID: id, store: env.store, requester: env.chatRequests)
        case let .sessionChat(route):
            SessionChatView(replica: replica, route: route, store: env.store, requester: env.chatRequests)
        case let .boardTarget(id):
            BoardTargetDetailView(replica: replica, writer: env.boardWriter, targetID: id)
        }
    }
}

extension View {
    /// The destinations of every route Now's stack carried, one per route type, each drawn through
    /// `NowStackScreen.resolve`. `InboxRoute.notDelivered` is the Inbox stack's own `InboxRoute` mapping.
    func nowDestinations(replica: WorkbenchReplicaModel) -> some View {
        navigationDestination(for: String.self) { NowStackRouteView(route: $0, replica: replica) }
            // An event detail pushed here opens its recap here (Open recap).
            .navigationDestination(for: CalendarRoute.self) { NowStackRouteView(route: $0, replica: replica) }
            .navigationDestination(for: AskRoute.self) { NowStackRouteView(route: $0, replica: replica) }
            .navigationDestination(for: SessionRoute.self) { NowStackRouteView(route: $0, replica: replica) }
            .navigationDestination(for: SessionChatRoute.self) { NowStackRouteView(route: $0, replica: replica) }
            .navigationDestination(for: BoardTargetRoute.self) { NowStackRouteView(route: $0, replica: replica) }
    }
}

/// A pushed value through `NowStackScreen.resolve`.
private struct NowStackRouteView: View {
    let route: AnyHashable
    let replica: WorkbenchReplicaModel

    var body: some View {
        if let screen = NowStackScreen.resolve(route) {
            NowStackDestination(screen: screen, replica: replica)
        }
    }
}
