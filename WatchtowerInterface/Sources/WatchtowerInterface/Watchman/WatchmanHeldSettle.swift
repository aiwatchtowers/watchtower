/// The words of a "Settle anyway" that waits because git could not say which repository the umbrella task is in
/// (`settle_held` on a merge card): one copy for the Mac's journal and the phone's merge cards.
public enum WatchmanHeldSettle {
    /// The line in place of "Checking…"; nil when the card's waiting tap is no held settle. `held` may stay on the
    /// card after a check replaced the settle, so `ask` decides too.
    public static func line(ask: String, held: Bool) -> String? {
        guard held, ask == "settle" else { return nil }
        return "Not settled yet: Watchman could not read the umbrella task's repository. It keeps trying."
    }
}
