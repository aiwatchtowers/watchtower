import SwiftUI
import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport

/// Settings → Mobile over `watchtower hub …` and its pairing sheet (go hub
/// plan 3 Task 23, mockups `docs/design/mockups/go-hub/index.html` §1–§13),
/// on fixture data (`acme`, Phone A / Phone B). The model is shown one read
/// of the hub; its own reads park, so the shot keeps that state.
@MainActor
enum MobileSettingsShotFixtures {
    enum Frame: String, CaseIterable {
        case empty, loading, error, busy, phones, narrow, off
        case swiftBesideGo = "swift-beside-go"
        case iCloud = "icloud"
        case keptRecordings = "kept-recordings"
        case keptRecordingsNarrow = "kept-recordings-narrow"
        // Go hub plan 4 Task 8 (coverage table rows 5–25, mockups §19–§21):
        // the raw value is the shot's name. Rows 8 and 9 (push off alone,
        // storage full alone) have no shot: a relay block always has a
        // connection line, so they show as rows 11 and 14.
        case relayConnected = "mobileSettingsRelayConnected"
        case relayConnecting = "mobileSettingsRelayConnecting"
        case relayUnavailable = "mobileSettingsRelayUnavailable"
        case mailboxFull = "mobileSettingsMailboxFull"
        case connectedPushOff = "mobileSettingsConnectedPushOff"
        case connectingPushOff = "mobileSettingsConnectingPushOff"
        case unavailablePushOff = "mobileSettingsUnavailablePushOff"
        case connectedQuotaHub = "mobileSettingsConnectedQuotaHub"
        case bothQuotas = "mobileSettingsBothQuotas"
        case hubAllLines = "mobileSettingsHubAllLines"
        case freePhoneOnRelay = "mobileSettingsFreePhoneOnRelay"
        case undeliveredOne = "mobileSettingsUndeliveredOne"
        case undeliveredMany = "mobileSettingsUndeliveredMany"
        case notificationsMissing = "mobileSettingsNotificationsMissing"
        case alertAccepted = "mobileSettingsAlertAccepted"
        case phoneAllLines = "mobileSettingsPhoneAllLines"
        case undeliveredNoToken = "mobileSettingsUndeliveredNoToken"
        case twoMailboxesFull = "mobileSettingsTwoMailboxesFull"
        case indicatorsNarrow = "mobileSettingsIndicatorsNarrow"
        // Push failure visible (#2837, mockups `push-failure-visible` A–C):
        // Apple refuses alerts for the relay's key, notifications off, both.
        case apnsRelayRefusal = "mobileSettingsApnsRelayRefusal"
        case notificationsOff = "mobileSettingsNotificationsOff"
        case pushBothLines = "mobileSettingsPushBothLines"
        // #2191 Task 6 (F7, ask #1813): an iCloud hub paused for iCloud keeps
        // Link with a relay, and keeps it off without one.
        case linkWithoutICloudRelay = "mobileSettingsLinkWithoutICloud-relay"
        case linkWithoutICloudNoRelay = "mobileSettingsLinkWithoutICloud-noRelay"

        // #2865 Task 2 (mockup frame 3): a row with its work-alerts and in-touch lines and a typing request.
        case phoneRowFacts = "mobilePhoneRowFacts"
        case phoneRowFactsNarrow = "mobilePhoneRowFacts-narrow"

        var name: String {
            switch self {
            case .empty: "mobileSettingsEmpty"
            case .loading: "mobileSettingsLoading"
            case .error: "mobileSettingsError"
            case .busy: "mobileSettingsBusy"
            case .phones: "mobileSettingsPhones"
            case .narrow: "mobileSettingsNarrow"
            case .off: "mobileSettingsOff"
            case .swiftBesideGo: "mobileSettingsSwiftBesideGo"
            case .iCloud: "mobileSettingsICloud"
            case .keptRecordings: "mobileSettingsKeptRecordings"
            case .keptRecordingsNarrow: "mobileSettingsKeptRecordings-narrow"
            default: rawValue
            }
        }

        var size: NSSize {
            switch self {
            case .narrow: NSSize(width: 380, height: 760)
            case .phoneRowFacts: NSSize(width: 640, height: 700)
            case .phoneRowFactsNarrow: NSSize(width: 320, height: 760)
            case .keptRecordingsNarrow: NSSize(width: 380, height: 900)
            case .loading, .error, .off, .swiftBesideGo: NSSize(width: 640, height: 140)
            case .iCloud: NSSize(width: 640, height: 520)
            case .linkWithoutICloudRelay, .linkWithoutICloudNoRelay: NSSize(width: 640, height: 780)
            case .empty: NSSize(width: 640, height: 460)
            case .keptRecordings: NSSize(width: 640, height: 740)
            case .busy, .phones: NSSize(width: 640, height: 680)
            case .indicatorsNarrow: NSSize(width: 480, height: 860)
            case .mailboxFull, .freePhoneOnRelay, .twoMailboxesFull: NSSize(width: 640, height: 780)
            case .relayConnected, .relayConnecting, .relayUnavailable, .connectedPushOff, .connectingPushOff,
                 .unavailablePushOff, .connectedQuotaHub, .bothQuotas, .hubAllLines, .undeliveredOne, .undeliveredMany,
                 .notificationsMissing, .alertAccepted, .phoneAllLines, .undeliveredNoToken,
                 .apnsRelayRefusal, .notificationsOff, .pushBothLines:
                NSSize(width: 640, height: 580)
            }
        }
    }

    /// Every pairing step and refusal (mockup §11–§13).
    enum Pairing: String, CaseIterable {
        case starting = "mobilePairingStarting"
        case qr = "mobilePairingQR"
        case waiting = "mobilePairingWaiting"
        case sas = "mobilePairingSAS"
        case linked = "mobilePairingLinked"
        case refused = "mobilePairingRefused"
        case expired = "mobilePairingRefused-expired"
        case unknownCode = "mobilePairingRefused-unknownCode"
        case notConfirmed = "mobilePairingRefused-notConfirmed"
        case tooMany = "mobilePairingRefused-tooMany"
        case unknownReason = "mobilePairingRefused-unknownReason"
        case failed = "mobilePairingFailed"
        // #2191 Task 6 (Q6): the Link confirmation that moves the Mac to Relay.
        // `sas` above is the line-absent state.
        case relayWarning = "mobilePairingSAS-relayWarning"
        case relayWarningLongName = "mobilePairingSAS-relayWarningLongName"
        case reprintAfterLink = "mobilePairingSAS-reprintAfterLink"
        case confirming = "mobilePairingConfirming"
        case failedAfterRelayWarning = "mobilePairingFailed-afterRelayWarning"
        // #2488 C: the QR step when the code is Relay-only.
        case qrRelayOnlyNoICloud = "mobilePairingQR-relayOnlyNoICloud"
        case qrRelayOnlyTransport = "mobilePairingQR-relayOnlyTransport"
        // #3547 (mockup pairing-sheet-choose-grants): `sas` above is a new
        // phone (frame 1), `linked` the result (frame 5), `confirming` the
        // locked step with the warning; a phone that asks to type (frame 2),
        // a re-linked one (frame 3), the locked step (frame 4).
        case sasAsksTyping = "mobilePairingSAS-asksTyping"
        case linking = "mobilePairingLinking"
        case linkingNarrow = "mobilePairingLinking-narrow"
        case linkedViewOnly = "mobilePairingLinked-viewOnly"
        case sasNarrow = "mobilePairingSAS-narrow"
        case sasRelink = "mobilePairingSASRelink"
        case sasRelinkNarrow = "mobilePairingSASRelink-narrow"
        case linkedNarrow = "mobilePairingLinked-narrow"

        var narrow: Bool { [.sasNarrow, .sasRelinkNarrow, .linkingNarrow, .linkedNarrow].contains(self) }

        /// The sheet's size: 380 wide (narrow 320), taller with a grants box.
        var size: NSSize {
            let width: CGFloat = narrow ? 320 : 380
            return switch self {
            case .sas, .sasNarrow, .sasAsksTyping, .sasRelink, .sasRelinkNarrow, .linking, .linkingNarrow:
                NSSize(width: width, height: narrow ? 620 : 560)
            case .relayWarning, .relayWarningLongName, .reprintAfterLink, .confirming: NSSize(width: width, height: 640)
            default: NSSize(width: width, height: 400)
            }
        }

        var refusal: String? {
            switch self {
            case .refused: "used_code"
            case .expired: "expired_code"
            case .unknownCode: "unknown_code"
            case .notConfirmed: "not_confirmed"
            case .tooMany: "too_many_requests"
            case .unknownReason: "something_new"
            default: nil
            }
        }
    }

    /// A fixed moment, so "switched by … today" reads the same every run.
    static let now = Date(timeIntervalSince1970: 1_793_620_800)

    static func screen(_ frame: Frame) -> AnyView {
        let defaults = UserDefaults(suiteName: "WatchtowerDesktopShots.mobileSettings") ?? .standard
        let clock: () -> Date = { now }
        let model = MobileSettingsModel(cli: ParkedHubCLI(), defaults: defaults, now: clock)
        switch frame {
        case .loading:
            break
        case .error:
            model.present(failure: "The hub state dir is locked and no hub answers on its control socket.")
        case .off:
            model.present(status: MobileHubCLI.Status(state: "off", reason: "policy_off"), phones: [], jobs: nil)
        case .swiftBesideGo:
            model.present(status: MobileHubCLI.Status(state: "off", reason: "swift_beside_go"), phones: [], jobs: nil)
        case .iCloud:
            // Today's iCloud lines: an unsigned build, the account's sentence, CloudKit slowing sync down.
            let cloud = MobileHubCLI.Status.CloudKit(account: "no_account", throttledSince: now.addingTimeInterval(-120), signed: false)
            var status = running()
            status = MobileHubCLI.Status(
                state: status.state, transport: status.transport, recordings: status.recordings, name: status.name,
                switchedAt: status.switchedAt, switchedBy: status.switchedBy, cloudKit: cloud
            )
            model.present(status: status, phones: [], jobs: nil)
        case .linkWithoutICloudRelay, .linkWithoutICloudNoRelay:
            let paused = MobileHubCLI.Status(
                state: "paused", reason: "no_icloud", transport: "cloudkit", recordings: "on", name: "Work Mac",
                cloudKit: MobileHubCLI.Status.CloudKit(account: "no_account"),
                relay: frame == .linkWithoutICloudRelay ? connectedRelay : nil
            )
            model.present(status: paused, phones: [phones[1]], jobs: nil)
        case .empty:
            model.present(status: running(), phones: [], jobs: nil)
        case .phones, .narrow:
            model.present(status: running(), phones: phones, jobs: nil)
        case .busy:
            model.present(status: running(recordings: "off"), phones: phones, jobs: nil)
            model.busy = [.recordings, .phone(phones[0].deviceID)]
        case .keptRecordings, .keptRecordingsNarrow:
            let kept = MobileHubCLI.Status.Kept(count: 3, removeAt: now.addingTimeInterval(12 * 86_400), dir: "/tmp/acme/recordings")
            let jobs = MobileHubCLI.RecordingJobs(ready: true, jobs: [
                .init(uploadID: "u-1", status: "failed", errorClass: "not_audio"),
                .init(uploadID: "u-2", status: "failed", errorClass: "transcription_failed")
            ])
            model.present(status: running(kept: kept), phones: [phones[0]], jobs: jobs)
        case .phoneRowFacts, .phoneRowFactsNarrow:
            model.present(status: running(), phones: [factsPhone()], jobs: nil)
        default:
            let (status, phones) = indicators(frame)
            model.present(status: status, phones: phones, jobs: nil)
        }
        return AnyView(MobileSettingsView(model: model)
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
            .detailBackground())
    }

    private static func factsPhone() -> MobileHubCLI.Phone {
        MobileHubCLI.Phone(
            deviceID: "AAAA0001", name: "iPhone A", scope: "shared", linkedAt: now.addingTimeInterval(-21 * 86_400),
            typingAllowed: false, typingRequested: true, permissionsAllowed: true, permissionsRequested: false,
            startSessionsAllowed: true, startSessionsGranted: true, transport: "cloudkit", alerts: "accepted",
            model: "iPhone 18 Pro", appVersion: "0.31.0", lastContactAt: now.addingTimeInterval(-300), workAlertsOff: true
        )
    }

    static func pairing(_ shot: Pairing) -> AnyView {
        let mac = shot == .relayWarningLongName ? "Design Studio Mac Pro (Basement)" : "Work Mac"
        let relayOnly: String? = switch shot {
        case .qrRelayOnlyNoICloud: MobilePairingModel.relayOnlyNoICloudWarning("no_account")
        case .qrRelayOnlyTransport: MobilePairingModel.relayOnlyTransportWarning
        default: nil
        }
        let expires = ISO8601DateFormatter().string(from: now.addingTimeInterval(581))
        let qr = #"{"event":"qr","url":"watchtower://link?d=eyJ2IjoxLCJob3N0IjoiYWNtZSJ9","expires_at":"\#(expires)"}"#
        let sas = sasLine()
        let parked: @Sendable (Duration) async -> Void = { _ in withUnsafeCurrentTask { $0?.cancel() } }
        let settings = MobileSettingsModel(
            cli: ParkedHubCLI(), defaults: UserDefaults(suiteName: "WatchtowerDesktopShots.mobileSettings") ?? .standard,
            now: { now }, sleep: parked
        )
        settings.present(status: running(), phones: pairingPhones(shot), jobs: nil)
        let model = MobilePairingModel(
            streamer: nil, macName: mac, relayOnlyWarning: { relayOnly }, phoneLookup: { id, _ in settings.phoneRow(id: id) },
            now: { now }, sleep: parked
        )
        let warnedSAS = sasLine(#","moves_to_relay":true"#)
        switch shot {
        case .relayWarning:
            model.receive(warnedSAS)
        case .relayWarningLongName:
            model.receive(sasLine(#","moves_to_relay":true"#, name: "Studio iPhone 17 Pro Max"))
        case .reprintAfterLink:
            // Link was pressed on 4827, then the phone's request changed: the
            // newer line asks again with its own code.
            model.receive(sas)
            model.markSent(.link)
            model.receive(sasLine(#","moves_to_relay":true"#, code: "1093"))
        case .confirming:
            model.receive(warnedSAS)
            model.markSent(.link)
        case .failedAfterRelayWarning:
            model.receive(warnedSAS)
            model.streamEnded("The hub is not running.")
        case .starting:
            break
        case .qr, .qrRelayOnlyNoICloud, .qrRelayOnlyTransport:
            model.receive(qr)
            model.tick()
        case .waiting:
            model.receive(qr)
            model.receive(#"{"event":"waiting"}"#)
            model.tick()
        case .sas, .sasNarrow, .sasAsksTyping, .sasRelink, .sasRelinkNarrow, .linking, .linkingNarrow:
            codeStep(shot, model)
        case .linked, .linkedNarrow, .linkedViewOnly:
            model.receive(sas)
            model.receive(#"{"event":"linked","device_id":"AAAA0001"}"#)
        case .failed:
            model.streamEnded("The hub is not running.")
        case .refused, .expired, .unknownCode, .notConfirmed, .tooMany, .unknownReason:
            model.receive(#"{"event":"refused","reason":"\#(shot.refusal ?? "")"}"#)
        }
        return AnyView(MobilePairingSheet(model: model, width: shot.size.width) {}
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .background(Surface.window))
    }

    /// The code step without the relay warning (mockup frames 1–4).
    private static func codeStep(_ shot: Pairing, _ model: MobilePairingModel) {
        let relink = [.sasRelink, .sasRelinkNarrow].contains(shot)
        model.receive(sasLine(shot == .sasAsksTyping ? #","typing_requested":true"# : "", relink: relink))
        guard [.linking, .linkingNarrow].contains(shot), let shown = model.question else { return }
        model.setGrant(.typing, true, answering: shown)
        model.setGrant(.permissions, true, answering: shown)
        model.markSent(.link)
    }

    /// The hub's `sas` line: a new phone's grants, or a re-linked one with typing and starting sessions kept.
    private static func sasLine(_ extra: String = "", code: String = "4827", name: String = "Phone A", relink: Bool = false) -> String {
        #"{"event":"sas","device_id":"AAAA0001","name":"\#(name)","code":"\#(code)"\#(extra),"linked_before":\#(relink),"#
            + #""grants":{"chat":true,"typing":\#(relink),"start_sessions":\#(relink),"permissions":false}}"#
    }

    /// The phones Settings has read under a pairing shot: none before the link;
    /// then Phone A as the hub stores it, with typing and permission prompts
    /// (alerts without a token), or with nothing allowed.
    private static func pairingPhones(_ shot: Pairing) -> [MobileHubCLI.Phone] {
        guard [.linked, .linkedNarrow, .linkedViewOnly].contains(shot) else { return [] }
        let allowed = shot != .linkedViewOnly
        return [MobileHubCLI.Phone(
            deviceID: "AAAA0001", name: "Phone A", scope: "shared", linkedAt: now,
            typingAllowed: allowed, typingRequested: true, permissionsAllowed: allowed, permissionsRequested: false,
            startSessionsAllowed: false, startSessionsGranted: false, transport: "relay", alerts: "no_token",
            chatAllowed: allowed, model: "iPhone 18 Pro", appVersion: "0.31.0", lastContactAt: now.addingTimeInterval(-20),
            workAlertsOff: false
        )]
    }

    /// A running Relay hub; its Relay row says connected unless `relay` says otherwise (phase 4 Task 8).
    static func running(
        recordings: String = "on", kept: MobileHubCLI.Status.Kept? = nil, relay: MobileHubCLI.RelayHealth? = connectedRelay
    ) -> MobileHubCLI.Status {
        MobileHubCLI.Status(
            state: "running", transport: "relay", recordings: recordings, name: "Work Mac",
            switchedAt: now.addingTimeInterval(-480), switchedBy: "AAAA0001", keptRecordings: kept, relay: relay
        )
    }

    static let connectedRelay = MobileHubCLI.RelayHealth(
        state: "connected", since: now.addingTimeInterval(-3600), lastSavedAt: now.addingTimeInterval(-120)
    )

    private static let phones = [
        MobileHubCLI.Phone(
            deviceID: "AAAA0001", name: "Phone A", scope: "shared", linkedAt: now.addingTimeInterval(-21 * 86_400),
            typingAllowed: true, typingRequested: false, permissionsAllowed: true, permissionsRequested: false,
            startSessionsAllowed: true, startSessionsGranted: true, transport: "relay"
        ),
        MobileHubCLI.Phone(
            deviceID: "BBBB0002", name: "Phone B", scope: "private", linkedAt: now.addingTimeInterval(-30 * 86_400),
            typingAllowed: false, typingRequested: true, permissionsAllowed: false, permissionsRequested: false,
            startSessionsAllowed: false, startSessionsGranted: false, transport: "cloudkit"
        )
    ]
}

/// A CLI whose every call waits until it is cancelled: the shot keeps the
/// read it was shown.
private struct ParkedHubCLI: CLIRunnerProtocol {
    func run(args: [String]) async throws -> Data {
        try await Task.sleep(for: .seconds(3600))
        throw CancellationError()
    }
}
