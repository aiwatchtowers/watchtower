import Darwin
import Foundation
import Security

/// Why the deck's signing key was not given to a program that asked for it.
package enum StreamDeckPeerRefusal: String, Sendable, Equatable { case notNode, notStreamDeck, notPlugin, unreadable }

/// One connected peer. Each call returns nil when the process cannot be read.
package protocol StreamDeckPeerReading {
    func peerSatisfies(_ requirement: String) -> Bool? // swiftlint:disable:this discouraged_optional_boolean
    func parentSatisfies(_ requirement: String) -> Bool? // swiftlint:disable:this discouraged_optional_boolean
    /// The peer's arguments without the program name.
    func arguments() -> [String]?
}

/// Who gets the deck's signing key: the signed Node that the Stream Deck software runs our plugin with. The
/// script's path comes from the peer's own memory, which a process can rewrite, so the third check stops a
/// plugin that does not try, not one written to take the key.
package enum StreamDeckPeerCheck {
    /// Node signed by the Node.js Foundation, or the copy Elgato signs.
    package static let nodeRequirement = "identifier node and anchor apple generic and "
        + "(certificate leaf[subject.OU] = HX7739G8FX or certificate leaf[subject.OU] = Y93VXCB8Q5)"
    package static let streamDeckRequirement = #"identifier "com.elgato.StreamDeck" and anchor apple generic "#
        + "and certificate leaf[subject.OU] = Y93VXCB8Q5"

    package static func pluginScript(home: String) -> String {
        home + "/Library/Application Support/com.elgato.StreamDeck/Plugins/com.watchtower.deck.sdPlugin/bin/plugin.js"
    }

    /// nil gives the key.
    package static func refusal(of peer: any StreamDeckPeerReading, home: String) -> StreamDeckPeerRefusal? {
        guard let isNode = peer.peerSatisfies(nodeRequirement) else { return .unreadable }
        guard isNode else { return .notNode }
        guard let isStreamDecks = peer.parentSatisfies(streamDeckRequirement) else { return .unreadable }
        guard isStreamDecks else { return .notStreamDeck }
        guard let arguments = peer.arguments() else { return .unreadable }
        let script = arguments.first { !$0.hasPrefix("-") }
        guard script == pluginScript(home: home) else { return .notPlugin }
        // The parent and the arguments were read by pid. The same run of the peer must still be there, or its pid
        // may have named another process.
        return peer.peerSatisfies(nodeRequirement) == true ? nil : .unreadable
    }

    /// The live check of a connected socket: the peer's audit token (`LOCAL_PEERTOKEN`).
    package static func live(_ fd: Int32) -> StreamDeckPeerRefusal? {
        guard let peer = LiveStreamDeckPeer(socket: fd) else { return .unreadable }
        return refusal(of: peer, home: NSHomeDirectory())
    }
}

/// The live reader. A peer is found by its audit token, which names one run of one process; its parent, and a
/// process named by hand, only by pid.
struct LiveStreamDeckPeer: StreamDeckPeerReading {
    let pid: pid_t
    /// What finds the process's running code: its audit token or its pid.
    private let guest: [CFString: Any]

    /// nil when the socket has no audit token.
    init?(socket fd: Int32) {
        var token = audit_token_t()
        var size = socklen_t(MemoryLayout<audit_token_t>.size)
        guard getsockopt(fd, SOL_LOCAL, LOCAL_PEERTOKEN, &token, &size) == 0,
              size == socklen_t(MemoryLayout<audit_token_t>.size) else { return nil }
        // The token's sixth word is the pid (audit_token_to_pid, which lives in libbsm).
        pid = pid_t(bitPattern: token.val.5)
        guest = [kSecGuestAttributeAudit: withUnsafeBytes(of: token) { Data($0) }]
    }

    init(pid: pid_t) {
        self.pid = pid
        guest = [kSecGuestAttributePid: pid]
    }

    /// The process's running code, nil when there is none to read.
    func code() -> SecCode? {
        var code: SecCode?
        guard SecCodeCopyGuestWithAttributes(nil, guest as CFDictionary, [], &code) == errSecSuccess else { return nil }
        return code
    }

    func peerSatisfies(_ requirement: String) -> Bool? { // swiftlint:disable:this discouraged_optional_boolean
        var compiled: SecRequirement?
        guard SecRequirementCreateWithString(requirement as CFString, [], &compiled) == errSecSuccess,
              let compiled, let code = code() else { return nil }
        switch SecCodeCheckValidity(code, [], compiled) {
        case errSecSuccess: return true
        case errSecCSReqFailed, errSecCSUnsigned: return false
        default: return nil
        }
    }

    func parentSatisfies(_ requirement: String) -> Bool? { // swiftlint:disable:this discouraged_optional_boolean
        guard let parent = parentPID() else { return nil }
        // launchd took over a process whose parent ended.
        guard parent > 1 else { return false }
        return Self(pid: parent).peerSatisfies(requirement)
    }

    func parentPID() -> pid_t? {
        var info = proc_bsdinfo()
        let size = Int32(MemoryLayout<proc_bsdinfo>.size)
        guard proc_pidinfo(pid, PROC_PIDTBSDINFO, 0, &info, size) == size else { return nil }
        return pid_t(bitPattern: info.pbi_ppid)
    }

    /// `KERN_PROCARGS2`: the argument count, the program's path, zero bytes up to the first argument (the
    /// program name), then each argument with a zero byte after it.
    func arguments() -> [String]? {
        var limit: Int32 = 0
        var limitSize = MemoryLayout<Int32>.size
        var limitName = [CTL_KERN, KERN_ARGMAX]
        guard sysctl(&limitName, 2, &limit, &limitSize, nil, 0) == 0, limit > 0 else { return nil }
        var bytes = [UInt8](repeating: 0, count: Int(limit))
        var size = bytes.count
        var name = [CTL_KERN, KERN_PROCARGS2, pid]
        guard sysctl(&name, 3, &bytes, &size, nil, 0) == 0, size > MemoryLayout<Int32>.size else { return nil }
        let count = Int(bytes.withUnsafeBytes { $0.loadUnaligned(as: Int32.self) })
        var rest = bytes[MemoryLayout<Int32>.size..<size].drop { $0 != 0 }.drop { $0 == 0 }
        var all: [String] = []
        while all.count < count {
            guard let end = rest.firstIndex(of: 0),
                  let argument = String(bytes: rest[..<end], encoding: .utf8) else { return nil }
            all.append(argument)
            rest = rest[(end + 1)...]
        }
        return Array(all.dropFirst())
    }
}
