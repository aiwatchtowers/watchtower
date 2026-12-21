import AppKit
import SwiftUI
@testable import WatchtowerDesktop
import WatchtowerCore

/// The production Always-on host section and link sheet (AOH Task 29), fed
/// the same JSON the tests use, to compare with the approved mockups
/// (`aoh-*` shots of `AOHPhase1MockShotFixtures`).
enum AlwaysOnHostShotFixtures {
    enum Frame: String, CaseIterable {
        case empty, emptyICloud, offLinked, standby, holding, handback, reasons, accountsStale, removing, removed
        case linkCode, linkSAS, linkDone, linkRefused

        var name: String { "alwaysOnHost-\(rawValue)" }

        var size: NSSize {
            switch self {
            case .linkCode, .linkSAS, .linkDone, .linkRefused: NSSize(width: 380, height: 0)
            default: NSSize(width: 640, height: 0)
            }
        }
    }

    @MainActor static var shots: [DesignShot] {
        Frame.allCases.map { frame in
            DesignShot(name: frame.name, size: frame.size) { screen(frame) }
        }
    }

    private typealias Fixture = AOHFixture

    @MainActor static func screen(_ frame: Frame) -> AnyView {
        switch frame {
        case .linkCode, .linkSAS, .linkDone, .linkRefused:
            return AnyView(AlwaysOnHostLinkSheet(model: link(frame)) {}.background(Color(nsColor: .windowBackgroundColor)))
        default:
            return AnyView(AlwaysOnHostSection(model: model(frame))
                .padding(.horizontal, Spacing.large)
                .padding(.vertical, Spacing.medium)
                .frame(maxWidth: .infinity, alignment: .topLeading)
                .detailBackground())
        }
    }

    @MainActor private static func model(_ frame: Frame) -> AlwaysOnHostModel {
        let model = AlwaysOnHostModel(cli: nil, streamer: nil) { Fixture.now }
        var hubOn = true
        var iCloud = false
        var statusJSON = Fixture.status()
        var accountsJSON: String? = Fixture.accounts()
        switch frame {
        case .empty:
            statusJSON = Fixture.status(linked: false)
            accountsJSON = nil
        case .emptyICloud:
            statusJSON = Fixture.status(linked: false)
            accountsJSON = nil
            iCloud = true
        case .offLinked:
            hubOn = false
            accountsJSON = nil
        case .holding:
            statusJSON = Fixture.status(block: Fixture.block(holder: "aoh", stalled: ["Slack · acme"]))
        case .handback:
            statusJSON = Fixture.status(block: Fixture.block(holder: "aoh", handback: true))
        case .reasons:
            statusJSON = Fixture.status(block: Fixture.block(
                reasons: ["relay_unavailable", "clock_unsynced", "llm_route_refused"], peerVersion: "1.40.0"))
        case .accountsStale:
            accountsJSON = Fixture.accounts(asOf: -3600)
        case .removing:
            statusJSON = Fixture.status(block: Fixture.block(unlinking: true), unlinking: "removing")
            accountsJSON = nil
        case .removed:
            statusJSON = Fixture.status(linked: false, removed: Fixture.removedOne)
            accountsJSON = nil
        default:
            break
        }
        let status = decode(AlwaysOnHostCLI.Status.self, statusJSON)
        let accounts = accountsJSON.flatMap { decode(AlwaysOnHostCLI.Accounts.self, $0) }
        if let status {
            model.present(status: status, accounts: accounts, hubOn: hubOn, iCloud: iCloud)
        }
        return model
    }

    @MainActor private static func link(_ frame: Frame) -> AlwaysOnHostLinkModel {
        let model = AlwaysOnHostLinkModel(streamer: nil)
        switch frame {
        case .linkSAS:
            model.receive(#"{"event":"aoh_sas","sas":"4821"}"#)
        case .linkDone:
            model.receive(#"{"event":"aoh_done","ok":true}"#)
        case .linkRefused:
            model.receive(#"{"event":"aoh_done","ok":false,"error":"bad_code"}"#)
        default:
            model.code = "KQ7M-2XHD"
        }
        return model
    }

    private static func decode<T: Decodable>(_ type: T.Type, _ json: String) -> T? {
        try? JSONDecoder().decode(type, from: Data(json.utf8))
    }
}
