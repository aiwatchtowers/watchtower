import SwiftUI
import WatchtowerKit

/// A screen Now's stack pushed, now pushed on the Inbox stack (three tabs spec §2): the next meeting's event (and its
/// recap, Open recap), an ask, a session, a session's chat, a board target and the Usage screen (the usage line). The Not delivered list is the Inbox's
/// own `InboxRoute.notDelivered` (`InboxDestination`).
enum NowStackScreen: Equatable {
    /// The next-meeting row's event id.
    case event(String)
    case calendar(CalendarRoute)
    case ask(Int64)
    case session(Int64)
    case sessionChat(SessionChatRoute)
    case boardTarget(Int64)
    case usage

    /// The screen a pushed value opens; nil for the Inbox's own routes and anything else.
    static func resolve(_ route: AnyHashable) -> Self? {
        switch route.base {
        case let id as String: .event(id)
        case let route as CalendarRoute: .calendar(route)
        case let route as AskRoute: .ask(route.id)
        case let route as SessionRoute: .session(route.id)
        case let route as SessionChatRoute: .sessionChat(route)
        case let route as BoardTargetRoute: .boardTarget(route.id)
        case is UsageRoute: .usage
        default: nil
        }
    }
}

/// A pushed screen's accessibility identifier, set on the drawn view itself beside it (never derived from the route
/// pushed): which screen a push drew, for the hosted stack tests.
enum ScreenID {
    static let notDelivered = "screen.notDelivered"
    static let inboxCard = "screen.inboxCard"
    static let event = "screen.event"
    static let recordings = "screen.recordings"
    static let recap = "screen.recap"
    static let ask = "screen.ask"
    static let session = "screen.session"
    static let sessionChat = "screen.sessionChat"
    static let boardTarget = "screen.boardTarget"
    static let agenda = "screen.agenda"
    static let macs = "screen.macs"
    static let settings = "screen.settings"
    static let macDetail = "screen.macDetail"
    static let usage = "screen.usage"
}

/// One `NowStackScreen` drawn.
struct NowStackDestination: View {
    @Environment(AppEnvironment.self) private var env
    let screen: NowStackScreen
    let replica: WorkbenchReplicaModel

    /// Each case's view carries its own `ScreenID`, so a case drawing the wrong view shows the wrong identifier.
    var body: some View {
        switch screen {
        case let .event(id), let .calendar(.event(id)):
            EventDetailView(eventID: id).accessibilityIdentifier(ScreenID.event)
        case .calendar(.recordings):
            RecordingsListView().accessibilityIdentifier(ScreenID.recordings)
        case let .calendar(.recap(id)):
            RecapView(transcriptID: id).accessibilityIdentifier(ScreenID.recap)
        case let .ask(id):
            AskView(replica: replica, drafts: env.askDrafts, answerer: env.askAnswerer, askID: id).accessibilityIdentifier(ScreenID.ask)
        case let .session(id):
            // A permission request's row opens its session (#517).
            SessionScreen(replica: replica, sessionID: id, store: env.store, requester: env.chatRequests)
                .accessibilityIdentifier(ScreenID.session)
        case let .sessionChat(route):
            SessionChatView(
                replica: replica, route: route, store: env.store, requester: env.chatRequests,
                recordConfirm: env.recordConfirm
            )
            .accessibilityIdentifier(ScreenID.sessionChat)
        case let .boardTarget(id):
            BoardTargetDetailView(replica: replica, writer: env.boardWriter, targetID: id).accessibilityIdentifier(ScreenID.boardTarget)
        case .usage:
            UsageScreen().accessibilityIdentifier(ScreenID.usage)
        }
    }
}

extension View {
    /// The destinations of every route Now's stack carried, one per route type, each drawn through
    /// `NowStackScreen.resolve`. `InboxRoute.notDelivered` is the Inbox stack's own `InboxRoute` mapping, its only one.
    func nowDestinations(replica: WorkbenchReplicaModel) -> some View {
        navigationDestination(for: String.self) { NowStackRouteView(route: $0, replica: replica) }
            // An event detail pushed here opens its recap here (Open recap).
            .navigationDestination(for: CalendarRoute.self) { NowStackRouteView(route: $0, replica: replica) }
            .navigationDestination(for: AskRoute.self) { NowStackRouteView(route: $0, replica: replica) }
            .navigationDestination(for: SessionRoute.self) { NowStackRouteView(route: $0, replica: replica) }
            .navigationDestination(for: SessionChatRoute.self) { NowStackRouteView(route: $0, replica: replica) }
            .navigationDestination(for: BoardTargetRoute.self) { NowStackRouteView(route: $0, replica: replica) }
            .navigationDestination(for: UsageRoute.self) { NowStackRouteView(route: $0, replica: replica) }
    }
}

/// A pushed value through `NowStackScreen.resolve`, a screen of the Inbox's detail stack (iPhone Duo spec §5).
struct NowStackRouteView: View {
    @Environment(AppEnvironment.self) private var env
    let route: AnyHashable
    let replica: WorkbenchReplicaModel

    var body: some View {
        if let screen = NowStackScreen.resolve(route) {
            // One screen per route (review C1), as `InboxTabView`'s own destinations.
            NowStackDestination(screen: screen, replica: replica)
                .id(route)
                .detailRoot(isFirst: env.navigation.inboxPath.count == 1)
                .onAppear { env.navigation.noteInboxRoot(route) }
        }
    }
}
