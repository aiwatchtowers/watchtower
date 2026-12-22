#if DEBUG
/// The feeds alive in the process, each asked whether it has work due on time alone (`BottomUpPlace.hasWorkDue`, the
/// blank check): the hosted feed tests take no next step while one has, so a step never starts in a landing and a
/// "nothing moves" never passes before the mover was due.
@MainActor
enum FeedWorkDue {
    private struct Watch {
        /// Held weakly: a feed that is gone drops out.
        weak var owner: AnyObject?
        let hasWorkDue: (AnyObject) -> Bool
    }

    private static var watched: [Watch] = []

    /// Drops the feeds gone first: a debug app run registers every feed it makes and never reads `any`.
    static func watch<Owner: AnyObject>(_ owner: Owner, _ hasWorkDue: @escaping (Owner) -> Bool) {
        watched.removeAll { $0.owner == nil }
        watched.append(Watch(owner: owner) { ($0 as? Owner).map(hasWorkDue) ?? false })
    }

    static var any: Bool {
        watched.removeAll { $0.owner == nil }
        return watched.contains { watch in watch.owner.map(watch.hasWorkDue) ?? false }
    }
}
#endif
