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

// MARK: - What the hub saved

extension PairingGrants {
    /// The stored grants of a linked phone; starting sessions counts only with typing.
    init(saved row: MobileSettingsModel.PhoneRow) {
        self.init(chat: row.chat, typing: row.typing, startSessions: row.startSessionsGranted && row.typing, permissions: row.permissions)
    }

    func has(_ grant: Kind) -> Bool {
        switch grant {
        case .chat: chat
        case .typing: typing
        case .startSessions: startSessions
        case .permissions: permissions
        }
    }
}

// MARK: - Copy (mockup pairing-sheet-choose-grants)

extension PairingGrants {
    static let boxTitle = "What this phone may do"
    static let boxDetail = "It always sees this Mac's board and sessions."
    private static let changeLater = "You can change this later in Settings → Mobile."
    static func footer(linkedBefore: Bool) -> String {
        linkedBefore ? "Linked before: this is its saved access. \(changeLater)" : changeLater
    }

    static let allowedTitle = "Allowed"
    static let changeAccess = "Change access in Settings → Mobile."

    /// The granted names, for the result.
    var allowedText: String {
        let names = Kind.allCases.filter(has).map(\.title)
        return names.isEmpty ? "Only viewing the board and sessions" : names.joined(separator: ", ")
    }

    /// The grants that do nothing until their switch on the iPhone is on; nil when none was given.
    var phoneSwitchText: String? {
        switch (typing, permissions) {
        case (true, true): "Typing and permission prompts also need their own switch on the iPhone."
        case (true, false): "Typing also needs its own switch on the iPhone."
        case (false, true): "Permission prompts also need their own switch on the iPhone."
        case (false, false): nil
        }
    }

    /// What the grant gives, under its switch; `requested`: the phone asks for it.
    func caption(_ grant: Kind, requested: Bool) -> String {
        switch grant {
        case .chat: "Ask the AI from the phone"
        case .typing: requested ? "The phone asks for it. \(Self.typingCaption)" : Self.typingCaption
        case .startSessions: typing ? "Starts a session on a board target" : "Needs typing"
        case .permissions: "Approves commands, one at a time"
        }
    }

    private static let typingCaption = "Sends text to sessions on this Mac"
}

extension PairingGrants.Kind {
    var title: String {
        switch self {
        case .chat: MobileSettingsModel.chatTitle
        case .typing: "Typing into sessions"
        case .startSessions: "Starting sessions"
        case .permissions: "Permission prompts"
        }
    }
}
