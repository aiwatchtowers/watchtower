import SwiftUI
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The phone session close frames (#2831, mockup screens 1, 4, 5, 6). The confirmation (screen 2) is a system dialog
/// and the open menus are system menus: `drawHierarchy` captures neither, so the menus are drawn as their item lists
/// and the dialog's copy is pinned by `SessionCloseWiringTests`.
extension ScreenshotTourTests {
    /// `SHOTS_ONLY=session-close` runs `testTheSessionCloseShots` alone.
    static let onlySessionClose = ProcessInfo.processInfo.environment["WATCHTOWER_SHOTS_ONLY"] == "session-close"

    func testTheSessionCloseShots() async throws {
        guard let path = ProcessInfo.processInfo.environment["WATCHTOWER_SHOTS_DIR"], Self.onlySessionClose else {
            throw XCTSkip("Only with make mobile-shots SHOTS_ONLY=session-close")
        }
        let dir = URL(fileURLWithPath: path, isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let (root, _) = try makeDemoRoot()
        let env = root.env
        let host = ScreenshotHost(directory: dir, env: env, linking: root.linking)
        try await poll({ Self.isHydrated(env) }, "the demo seed hydrated")

        // Screens 1 and 6: the items the session menu and the row's long press offer under the typing grant.
        let replica = env.workbenchReplica.snapshot
        let grant = DeviceGrant(
            deviceID: DemoSeed.device.deviceID, hubID: "hub", name: "Demo iPhone", scope: .private, linked: true,
            typingAllowed: true, startSessionsAllowed: false
        )
        let live = SessionActionsModel(
            session: try XCTUnwrap(replica.session(10)), snapshot: replica, inFlight: [], now: Date(), grant: grant,
            typingRequested: true
        )
        try await host.capture("session-close-menu", MenuItemsShot(items: WorkchatModel.menu(actions: live, targetID: 430)))
        try await host.capture("session-close-context", MenuItemsShot(items: WorkchatModel.listMenu(actions: live)))

        let echoes = DemoSeed.closeEchoes(now: Date())
        // Screen 5: the kept card in session 15's chat.
        for echo in echoes where echo.entityID == "15" { env.sessionStarts.receiveApplied(echo) }
        try await host.capture("session-close-kept", NavigationStack {
            WorkchatView(replica: env.workbenchReplica, sessionID: 15, store: env.store, requester: env.chatRequests) { _, _ in }
        }, settle: .milliseconds(1_200))

        // Screen 4: "Session closed" over the workbench (the app hosts it over every tab, `RootTabView`) (shown for `SessionStarter.toastTime`).
        for echo in echoes where echo.entityID == "17" { env.sessionStarts.receiveApplied(echo) }
        try await host.capture("session-close-toast", NavigationStack {
            WorkbenchView(replica: env.workbenchReplica, writer: env.boardWriter, workbenchID: DemoSeed.acmeID, segment: .sessions)
        }.overlay(alignment: .bottom) { CloseToastOverlay() })

        let written = try FileManager.default.contentsOfDirectory(atPath: path).filter { $0.hasPrefix("session-close-") }
        XCTAssertEqual(written.count, 2 * 4)
    }
}

/// An open menu drawn as its items (a system menu cannot be opened in a shot): a divider above a section's first,
/// red for a destructive one.
private struct MenuItemsShot: View {
    let items: [WorkchatMenuItem]

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            ForEach(items, id: \.self) { item in
                if item.startsSection, item != items.first { Divider() }
                HStack {
                    Text(item.title)
                    Spacer()
                    Image(systemName: item.systemImage)
                }
                .foregroundStyle(item.isDestructive ? PhoneTone.red.color : .primary)
                .padding(.horizontal, Spacing.large)
                .frame(minHeight: PhoneMetrics.minTouch)
            }
        }
        .background(.regularMaterial, in: RoundedRectangle(cornerRadius: Radius.container, style: .continuous))
        .padding(Spacing.large)
        .frame(maxHeight: .infinity, alignment: .top)
    }
}
