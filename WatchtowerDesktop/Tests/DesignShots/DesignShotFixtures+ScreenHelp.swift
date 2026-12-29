import AppKit
import ChatUI
import DesignKit
import SwiftUI
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport
import XCTest

/// The "?" of the menu, its card and the help panel (quiet start mockup §7): the real menu column and the real card,
/// drawn where the popover puts it. The card's button is not lit here: open, it would put a real popover up.
@MainActor
enum ScreenHelpShotFixtures {
    private static var apps: [AppState] = []
    private static var paths: [String] = []

    static func cleanUp() {
        for chat in apps.flatMap({ [$0.chatViewModel, $0.helpViewModel] }).compactMap({ $0 }) {
            chat.conversation.stop()
            chat.list.stop()
        }
        apps = []
        paths.forEach(TestDatabase.cleanup(path:))
        paths = []
    }

    static let shots: [DesignShot] = [
        DesignShot(name: "screen-help-targets", prepare: { try await window(.targets) }, size: size),
        DesignShot(name: "screen-help-inbox", prepare: { try await window(.inbox) }, size: size),
        DesignShot(name: "screen-help-usage", prepare: { try await window(.usage) }, size: size),
        DesignShot(name: "screen-help-menu-folded", prepare: { try await window(.targets, folded: true) }, size: size),
        DesignShot(name: "screen-help-no-ai", prepare: { try await window(.targets, tool: .notFound) }, size: size),
        DesignShot(name: "screen-help-no-ai-inbox", prepare: { try await window(.inbox, tool: .notFound) }, size: size),
        DesignShot(name: "screen-help-panel-not-signed-in", prepare: { try await notSignedIn() }, size: NSSize(width: 460, height: 600))
    ]

    private static let size = NSSize(width: 760, height: 580)

    private static func app(_ tool: AgentLookup, engine: HelpChatEngine) throws -> AppState {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        paths.append(path)
        let app = AppState.isolated()
        app.databaseManager = manager
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "ScreenHelpShots.\(UUID().uuidString)"))
        app.chatEnvironment = ChatEnvironment(client: engine, defaults: defaults) { engine.now }
        app.screenHelp.provider = { "claude" }
        app.screenHelp.locateTool = { _ in tool }
        apps.append(app)
        return app
    }

    private static func window(
        _ tab: SidebarDestination, folded: Bool = false, tool: AgentLookup = .found("/opt/acme/claude")
    ) async throws -> AnyView {
        let app = try app(tool, engine: HelpChatEngine())
        app.selectedDestination = tab
        app.toggleScreenHelp()
        if tool == .notFound {
            let isRead = await settles { app.screenHelp.isToolMissing }
            XCTAssertTrue(isRead)
        }
        app.closeScreenHelp()
        let menu: CGFloat = folded ? 52 : 180
        return AnyView(
            HStack(spacing: 0) {
                VStack(spacing: 0) {
                    SidebarTopRow(showMenu: .constant(!folded))
                    SidebarView(selection: .constant(tab), compact: folded)
                }
                .frame(width: menu)
                .background(Color(nsColor: .windowBackgroundColor))
                Divider()
                Text(tab.title)
                    .font(.title3.weight(.semibold))
                    .padding(Spacing.large)
                    .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topTrailing)
                    .detailBackground()
            }
            .overlay(alignment: .topLeading) {
                ScreenHelpCard(destination: tab)
                    .popoverSurface()
                    .background(.regularMaterial, in: RoundedRectangle(cornerRadius: Radius.container))
                    .overlay(RoundedRectangle(cornerRadius: Radius.container).strokeBorder(Fill.on))
                    .padding(.leading, menu + Spacing.regular)
                    .padding(.top, Spacing.small)
            }
            .environment(app)
            .frame(width: size.width, height: size.height)
        )
    }

    private static func notSignedIn() async throws -> AnyView {
        let engine = HelpChatEngine()
        let app = try app(.found("/opt/acme/claude"), engine: engine)
        app.selectedDestination = .targets
        app.toggleScreenHelp()
        await app.press(ScreenHelpTable.help(for: .targets).questions[0])
        let help = try XCTUnwrap(app.helpViewModel)
        _ = await settles { help.conversation.isTurnRunning }
        engine.finish(try XCTUnwrap(help.conversationID), code: "auth")
        let isRead = await settles { help.messages.last?.errorCode == "auth" }
        XCTAssertTrue(isRead)
        return AnyView(HelpChatPanel(chatVM: help, kind: .help).environment(app)
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .detailBackground())
    }
}
