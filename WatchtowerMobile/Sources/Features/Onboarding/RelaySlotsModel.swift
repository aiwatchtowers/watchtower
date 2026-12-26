import Foundation
import WatchtowerHostedRelay

/// The three-slots screen (relay spec §8, mockup sections 6 and 7.3): the relay account already holds
/// `HostedRelayLimits.maxMacSlots` Macs, so a new Mac links over Relay only after one is removed. No iCloud option:
/// the Mac being added runs over Relay. The same list opens from the Relay card at any count (`managing`, #3548), where
/// it only frees slots. Every line of copy is here.
struct RelaySlotsModel: Equatable {
    /// What Remove does for a Mac in a slot.
    enum Kind: Equatable {
        /// Linked on this iPhone: its whole unlink (farewell, then `remove_slot`), after the unlink confirmation.
        case linkedHere(hubID: String)
        /// A confirmed link still finishing: its cancel path, after the cancel confirmation.
        case finishing(hubID: String)
        /// A Mac not on this iPhone: `remove_slot` only.
        case unknown
    }

    enum Action: Equatable {
        case remove
        case removing
        case tryAgain

        var title: String {
            switch self {
            case .remove: "Remove"
            case .removing: "Removing…"
            case .tryAgain: "Try Again"
            }
        }
    }

    struct Row: Identifiable, Equatable {
        /// The Mac's relay device id.
        let id: String
        let name: String
        /// "Finishing link" for a confirmed link still finishing.
        let sub: String?
        let kind: Kind
        let action: Action
        /// Another row's removal is running.
        let isDisabled: Bool
    }

    /// A row's name, sub line and kind kept while its removal runs or after it failed.
    struct Pinned: Equatable {
        let name: String
        let sub: String?
        let kind: Kind
    }

    /// The confirmation before a Remove (for a Mac not on this iPhone only from the Relay card).
    struct Ask: Identifiable, Equatable {
        let mac: String
        /// The row's kind it was asked for.
        let kind: Kind
        let title: String
        let message: String?
        let confirm: String
        let keep: String

        var id: String { mac }
    }

    static let navigationTitle = "Add tower"
    static let managingNavigationTitle = "Towers on Relay"
    static let cancelTitle = "Cancel"
    static let doneTitle = "Done"
    static let managingTitle = "These towers use your Relay subscription. Remove one you no longer use."
    static let emptyTitle = "No towers use your Relay subscription."
    static let footnote = "Up to \(replacementsPer30Days) replacements in 30 days."
    static let failedTitle = "Couldn't remove the tower. Try again."
    static let unknownMacName = "A tower not on this iPhone"
    static let finishingSub = "Finishing link"
    /// The relay's replacement limit (Worker `slotReplacementsPer30Days`).
    static let replacementsPer30Days = 5

    let title: String
    let rows: [Row]
    let isLoading: Bool
    let navigationTitle: String
    let closeTitle: String
    /// Reads the account again; nil unless the read failed.
    let retryTitle: String?

    var footnote: String { Self.footnote }

    /// `state` from the link flow; each Mac named from the registry (`LinkRecord.names(relayMac:)`), else from a confirmed
    /// link still finishing, else "A Mac not on this iPhone".
    init(state: RelaySlotsState, links: [HubRow], promoted: [PromotedLink]) {
        title = Self.title(state)
        isLoading = state.loading
        navigationTitle = state.managing ? Self.managingNavigationTitle : Self.navigationTitle
        closeTitle = state.managing ? Self.doneTitle : Self.cancelTitle
        retryTitle = state.noAnswer != nil ? Action.tryAgain.title : nil
        rows = state.macs.map { mac in
            let kind: Kind
            let name: String
            var sub: String?
            if let pinned = state.pinned[mac] {
                kind = pinned.kind
                name = pinned.name
                sub = pinned.sub
            } else if let row = links.first(where: { $0.link.names(relayMac: mac) }) {
                kind = .linkedHere(hubID: row.hubID)
                name = row.link.macName
            } else if let link = promoted.first(where: { $0.macDeviceID == mac }) {
                kind = .finishing(hubID: link.hubID)
                name = link.macName
                sub = Self.finishingSub
            } else {
                kind = .unknown
                name = Self.unknownMacName
            }
            let action: Action = state.removing == mac ? .removing : state.failed == mac ? .tryAgain : .remove
            return Row(
                id: mac, name: name, sub: sub, kind: kind, action: action,
                isDisabled: state.removing != nil && state.removing != mac
            )
        }
    }

    /// What Remove does now for the Mac `mac`.
    static func kind(of mac: String, links: [HubRow], promoted: [PromotedLink]) -> Kind {
        if let row = links.first(where: { $0.link.names(relayMac: mac) }) { return .linkedHere(hubID: row.hubID) }
        if let link = promoted.first(where: { $0.macDeviceID == mac }) { return .finishing(hubID: link.hubID) }
        return .unknown
    }

    private static func title(_ state: RelaySlotsState) -> String {
        if let noAnswer = state.noAnswer { return noAnswer.line }
        if state.failed != nil { return failedTitle }
        guard state.managing else {
            return "Your subscription already has \(HostedRelayLimits.maxMacSlots) towers. Remove one to add this tower over Relay."
        }
        return state.macs.isEmpty && !state.loading ? emptyTitle : managingTitle
    }

    /// The screen's colours (spec §14: never orange): the Mac icons and the actions.
    var toneUses: [ToneUse] {
        rows.flatMap { row in
            [
                ToneUse(element: "slot \(row.id) icon", tone: .secondary, role: .mac),
                ToneUse(element: "slot \(row.id) action", tone: .accent, role: .info)
            ]
        }
    }

    /// The confirmation `row`'s Remove asks first; nil asks nothing (and a Try Again, whose removal was confirmed).
    /// `managing`: from the Relay card a Mac not on this iPhone asks too, since it may be one still in use.
    static func ask(for row: Row, managing: Bool = false) -> Ask? {
        guard row.action == .remove else { return nil }
        switch row.kind {
        case .linkedHere:
            return Ask(
                mac: row.id, kind: row.kind, title: "Unlink \(row.name)?",
                message: "This phone forgets the tower's data. Changes still waiting for the tower are not sent.",
                confirm: "Unlink", keep: "Cancel"
            )
        case .finishing:
            return Ask(
                mac: row.id, kind: row.kind, title: MacsModel.cancelQuestion(row.name), message: nil,
                confirm: MacsModel.cancelLink, keep: MacsModel.keepTrying
            )
        case .unknown:
            guard managing else { return nil }
            return Ask(
                mac: row.id, kind: row.kind, title: "Remove this tower from Relay?",
                message: "It isn't linked on this iPhone. If you still use it, you can link it again with a new code.",
                confirm: Action.remove.title, keep: cancelTitle
            )
        }
    }
}

/// The slots screen's state (`LinkingViewModel.relaySlots`): the Macs in slots, which one is being removed, and
/// which removal failed. `finishing` names the confirmed link the screen was opened for from Settings → Macs
/// (Manage Macs); nil while it shows on the link screen, before the owner confirmed.
struct RelaySlotsState: Equatable {
    var macs: [String] = []
    var removing: String?
    var failed: String?
    /// The removed Mac's row as it read when Remove was pressed: an unlink ends its registry row before
    /// `remove_slot` answers, and the row keeps its name and kind while removing and after a failure.
    var pinned: [String: RelaySlotsModel.Pinned] = [:]
    var finishing: String?
    /// The account state is being read (Manage Macs, the Relay card).
    var loading = false
    /// Opened from the Relay card at any count (#3548): a removal only frees the slot, no link goes on after it.
    var managing = false
    /// Why the account state could not be read; nil while it was, or is being read.
    var noAnswer: RelayNoAnswer?
    /// The read that fills this screen: one that answers after the screen closed or opened again changes nothing.
    var read: UUID?
}
