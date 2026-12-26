import SwiftUI
import WatchtowerE2ETesting
import WatchtowerHostedRelay
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// D1–D10: the Relay card's Delete Relay Account row, its confirmation and each answer, for the by-eye comparison with
/// `docs/design/mockups/relay-account-deletion/` (#3349). Part of `SHOTS_ONLY=relay-phase4`. Work Mac is linked over
/// iCloud, Home Mac over Relay alone. D4 and D7 run over a deletion whose wipe ran and moved Work Mac, so its line says
/// the account was deleted. D9 is onboarding Welcome after a deletion that unlinked the last Mac.
extension ScreenshotTourTests {
    func captureDeletion(
        host: ScreenshotHost,
        origin: RelayOrigin,
        at: Date,
        now: Date
    ) async throws -> [ScreenshotHost.IndexRow] {
        let env = host.env
        var rows: [ScreenshotHost.IndexRow] = []
        func shot(_ number: String, _ slug: String, _ reached: String, _ view: some View) async throws {
            try await host.captureThree("\(number)-\(slug)", view, narrowScroll: Self.toTheEnd)
            rows.append(ScreenshotHost.IndexRow(
                number: number, view: "MacsView", source: "Features/Settings/MacsView.swift", reached: "\(reached), light/dark/narrow"
            ))
        }
        func macLink(_ id: String, _ name: String) -> LinkRecord {
            LinkRecord(
                hubID: id, macName: name, scope: .private, ownerName: "", userRecordName: "", nonce: id,
                dataShareURL: nil, relayShareURL: nil, deviceID: DemoSeed.device.deviceID, linkedAt: now
            )
        }
        func card(
            _ phase: RelayAccountCenter.Phase,
            _ state: RelayAccountDeletion.State,
            identity: Bool = true,
            subscription: StoreKitSubscription = .inactive
        ) throws -> RelayCardModel {
            try XCTUnwrap(RelayCardModel(
                availability: .available(origin), phase: phase, unconfirmedPurchase: false, deletion: state,
                hasIdentity: identity, subscription: subscription
            ))
        }
        var home = macLink("d-home", "Home Mac")
        home.setRelay(mac: DemoSeed.Relay.workMac)
        home.switchedBy = DemoSeed.device.deviceID
        home.switchedAt = at
        let work = macLink("d-work", "Work Mac")
        let bothMacs = try macsLinking([work, home], now: now)
        let workOnly = try macsLinking([work], now: now)
        var workAfter = work
        workAfter.switchedBy = RelayAccountDeletion.deletedReason
        workAfter.switchedAt = at.addingTimeInterval(120)
        let afterDeletion = try macsLinking([workAfter], now: now)
        let paying = RelayAccountCenter.Phase.paying(grace: false, macs: ["d-home"])
        let payingEmpty = RelayAccountCenter.Phase.paying(grace: false, macs: [])
        let frames: [((String, String), String, RelayCardModel, LinkingViewModel)] = [
            (("D1", "relay-delete-row"), "the Relay card's last row", try card(paying, .idle), bothMacs),
            (("D3", "relay-delete-deleting"), "Delete Account confirmed", try card(paying, .deleting), bothMacs),
            (("D5", "relay-delete-refused"), "Relay refused the deletion", try card(payingEmpty, .refused(unlinked: ["Home Mac"])), workOnly),
            (("D6", "relay-delete-waiting"), "no answer from Relay", try card(payingEmpty, .waiting), workOnly),
            (("D8", "relay-delete-not-started"), "the marker could not be saved", try card(paying, .notStarted), bothMacs)
        ]
        for ((number, slug), reached, model, macs) in frames {
            try await shot(number, slug, "bare stack, \(reached)", NavigationStack { MacsView(card: model) }.environment(macs))
        }
        let idle = try card(paying, .idle)
        try await shot(
            "D2", "relay-delete-confirmation",
            "bare stack, Delete Relay Account pressed. The dialog is not captured (iOS 26 draws it outside drawHierarchy); "
                + "its copy is asserted in RelayAccountDeletionCopyTests",
            NavigationStack { MacsView(card: idle, confirmingDeletion: (["Home Mac"], ["Work Mac"])) }.environment(bothMacs)
        )

        let wiped = try makeDefaults()
        wiped.set(at.addingTimeInterval(120), forKey: RelayAccountDeletion.accountDeletedAtKey)
        wiped.set(true, forKey: RelayAccountDeletion.accountDeletedKey)
        env.relayDeletion = RelayAccountDeletion(
            link: RelayAccountLink(hasIdentity: { false }, account: { nil }, events: { nil }), towers: FakeDeletionTowers([]),
            defaults: wiped
        )
        defer { env.relayDeletion = nil }
        let deleted = try card(.free(ended: false), .deleted(untold: []), identity: false, subscription: .active)
        try await shot(
            "D4", "relay-delete-deleted", "bare stack, the deletion confirmed",
            NavigationStack { MacsView(card: deleted) }.environment(afterDeletion)
        )
        let untold = try card(.free(ended: false), .deleted(untold: ["Home Mac"]), identity: false, subscription: .active)
        try await shot(
            "D7", "relay-delete-deleted-untold", "bare stack, the deletion confirmed, Home Mac not told",
            NavigationStack { MacsView(card: untold) }.environment(afterDeletion)
        )
        rows.append(try await captureDeletionOnboarding(host: host, origin: origin, now: now))
        rows.append(try await captureManagedSlots(host: host, now: now))
        return rows
    }

    /// D10: the slots screen from the Relay card's towers row, 1 of 3 taken by a tower not on this iPhone (#3548).
    private func captureManagedSlots(host: ScreenshotHost, now: Date) async throws -> ScreenshotHost.IndexRow {
        let clock = FakeLinkClock(now: now)
        let relay = FakeRelayOps(clock: clock)
        relay.slots = [DemoSeed.Relay.unknownMac]
        let device = DemoSeed.device
        let linking = LinkingViewModel(
            access: FakeLinkAccess(log: LinkEventLog()), store: LinkStore(defaults: try makeDefaults()),
            identity: DeviceIdentity(deviceID: device.deviceID, name: device.name, model: device.model, appVersion: device.appVersion),
            keys: try InMemoryPhoneKeyStore(identity: TestE2E.deviceIdentity), clock: clock, relay: relay
        )
        await linking.manageAccountSlots()
        try await host.captureThree("D10-relay-slots-managing", RelaySlotsView {}.environment(linking), narrowScroll: Self.toTheEnd)
        return ScreenshotHost.IndexRow(
            number: "D10", view: "RelaySlotsView", source: "Features/Onboarding/RelaySlotsView.swift",
            reached: "the Relay card's towers row pressed, 1 of 3 taken, light/dark/narrow"
        )
    }

    /// D9: onboarding Welcome after a deletion that unlinked the last Mac (Home Mac not told), StoreKit's answer unknown.
    private func captureDeletionOnboarding(host: ScreenshotHost, origin: RelayOrigin, now: Date) async throws -> ScreenshotHost.IndexRow {
        let card = try XCTUnwrap(RelayCardModel(
            availability: .available(origin), phase: .free(ended: false), unconfirmedPurchase: false,
            deletion: .deleted(untold: ["Home Mac"]), hasIdentity: false, subscription: .unknown
        ))
        let view = WelcomeView(card: card).environment(try macsLinking([], now: now))
        try await host.captureThree("D9-relay-delete-deleted-onboarding", view, narrowScroll: Self.toTheEnd)
        return ScreenshotHost.IndexRow(
            number: "D9", view: "WelcomeView", source: "Features/Onboarding/WelcomeView.swift",
            reached: "Welcome, the deletion unlinked the last Mac, StoreKit's answer unknown, light/dark/narrow"
        )
    }
}
