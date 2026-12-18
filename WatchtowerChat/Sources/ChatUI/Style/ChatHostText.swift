import SwiftUI

/// The lines that name the machine holding the chat (#1783): where the whole of a cut message or artifact is, and
/// where a Slack card's workspace is chosen. Each app injects its own (`.environment(\.chatHostText, …)`): the Mac its
/// own words, the phone the tower's name ("your tower" without one, `TowerWordGuardTests`). The default names no
/// machine and is meant for tests and previews.
public struct ChatHostText: Equatable, Sendable {
    public var messageCut: String
    public var artifactCut: String
    public var chooseSlackWorkspace: String
    /// A chat's built-in call whose args reached this device clipped: it offers no Allow here, so say where to answer.
    public var builtinCallCut: String
    /// A Watchman proposal whose args reached this device clipped: no Approve here.
    public var proposalCut: String
    /// A `browser_grant` card on a screen that sends no answer: where to allow it.
    public var browserGrantElsewhere: String
    /// A `browser_signin` card on a screen without the browser panel: where to sign in.
    public var browserSigninElsewhere: String

    public init(
        messageCut: String,
        artifactCut: String,
        chooseSlackWorkspace: String,
        builtinCallCut: String = "This call is too long to show in full here — answer it where it is shown whole.",
        proposalCut: String = "This proposal is too long to show in full here — answer it where it is shown whole.",
        browserGrantElsewhere: String = "Answer in the agent's chat to allow.",
        browserSigninElsewhere: String = "Sign in where the agent's browser is open."
    ) {
        self.messageCut = messageCut
        self.artifactCut = artifactCut
        self.chooseSlackWorkspace = chooseSlackWorkspace
        self.builtinCallCut = builtinCallCut
        self.proposalCut = proposalCut
        self.browserGrantElsewhere = browserGrantElsewhere
        self.browserSigninElsewhere = browserSigninElsewhere
    }

    /// The lines with the machine's name in a sentence ("Acme Mac", "your tower").
    public init(hostName: String) {
        self.init(
            messageCut: "This message is cut here; the whole text is on \(hostName).",
            artifactCut: "This artifact is cut here; the whole text is on \(hostName).",
            chooseSlackWorkspace: "Choose a workspace on \(hostName) before approving",
            builtinCallCut: "This call is too long to show in full here — answer it on \(hostName).",
            proposalCut: "This proposal is too long to show in full here — answer it on \(hostName).",
            browserGrantElsewhere: "To allow, answer in the agent's chat or on \(hostName)."
        )
    }

    public static let plain = Self(hostName: "your tower")
}

private struct ChatHostTextKey: EnvironmentKey {
    static let defaultValue = ChatHostText.plain
}

extension EnvironmentValues {
    /// The lines that name the machine holding the chat; `ChatHostText.plain` unless the app injects its own.
    public var chatHostText: ChatHostText {
        get { self[ChatHostTextKey.self] }
        set { self[ChatHostTextKey.self] = newValue }
    }
}
