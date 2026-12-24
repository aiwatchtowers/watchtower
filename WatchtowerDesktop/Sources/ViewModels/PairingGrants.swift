import Foundation

/// The four grants of a phone the owner is about to link: the pairing sheet's
/// switches, and the `grants` object of its answer.
struct PairingGrants: Equatable, Sendable {
    var chat, typing, startSessions, permissions: Bool

    enum Kind: CaseIterable, Sendable { case chat, typing, startSessions, permissions }

    /// Turning typing off also turns startSessions off; startSessions cannot
    /// turn on while typing is off.
    mutating func set(_ grant: Kind, _ on: Bool) {
        switch grant {
        case .chat: chat = on
        case .typing:
            typing = on
            if !on { startSessions = false }
        case .startSessions: startSessions = on && typing
        case .permissions: permissions = on
        }
    }

    /// Keys in alphabetical order.
    var json: String {
        "{\"chat\":\(chat),\"permissions\":\(permissions),\"start_sessions\":\(startSessions),\"typing\":\(typing)}"
    }
}
