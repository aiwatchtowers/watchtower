/// What the composer's round button is (#2065 §5). With `sendWhileStreaming` (the Workchat; the AI chat on the Mac and
/// the phone, whose composer queues the message behind the running turn) it is Send whenever the field holds
/// something to send, in every state, and Stop only with nothing to send while the agent works — Claude Code's own
/// behaviour. Without it (the embedded chats) it is Stop for as long as a reply streams.
public enum ComposerButtonMode: Equatable {
    case sendButton(active: Bool)
    case stopButton(active: Bool)

    /// `stopOnlyWhenActive` (the phone's Tune sheet): a reply this client may not stop (the Mac's, another phone's)
    /// shows Send, off while it runs, never a Stop that does nothing.
    public static func resolve(
        isStreaming: Bool, sendWhileStreaming: Bool, canSend: Bool, canStop: Bool, stopOnlyWhenActive: Bool = false
    ) -> Self {
        guard isStreaming, canStop || !stopOnlyWhenActive else { return .sendButton(active: canSend) }
        if sendWhileStreaming && canSend { return .sendButton(active: true) }
        return .stopButton(active: canStop)
    }
}
