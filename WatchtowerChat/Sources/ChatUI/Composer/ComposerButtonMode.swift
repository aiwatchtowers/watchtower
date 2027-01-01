/// What the composer's round button is (#2065 §5). With `sendWhileStreaming` (the Workchat; the AI chat on the Mac and
/// the phone, and the Mac's embedded chats, which queue the message behind the running turn) it is Send whenever the field holds
/// something to send, in every state, and Stop only with nothing to send while the agent works — Claude Code's own
/// behaviour. Without it, it is Stop for as long as a reply streams.
public enum ComposerButtonMode: Equatable {
    case sendButton(active: Bool)
    case stopButton(active: Bool)

    /// `stopOnlyWhenActive` (the phone's Tune sheet): a reply this client may not stop (the Mac's, another phone's)
    /// shows Send, off while it runs, never a Stop that does nothing. `sendPaused`: what the field holds goes in a
    /// moment (`ChatComposerFieldConfig.sendPaused`), so the button stays Send, off, instead of turning into Stop.
    public static func resolve(
        isStreaming: Bool,
        sendWhileStreaming: Bool,
        canSend: Bool,
        canStop: Bool,
        stopOnlyWhenActive: Bool = false,
        sendPaused: Bool = false
    ) -> Self {
        guard isStreaming, canStop || !stopOnlyWhenActive else { return .sendButton(active: canSend) }
        if sendWhileStreaming && canSend { return .sendButton(active: true) }
        if sendWhileStreaming && sendPaused { return .sendButton(active: false) }
        return .stopButton(active: canStop)
    }
}
