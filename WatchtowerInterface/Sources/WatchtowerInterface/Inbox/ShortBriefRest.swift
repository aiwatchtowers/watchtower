/// "What else happened" of one short brief: the full brief under its lines,
/// open or closed (short brief design, C86). One rule for the Mac and the
/// phone; each keeps a value per brief day for as long as it runs.
///
/// It starts as Go says (`ShortBrief.restOpen`), then the owner's press
/// holds. Go's change to open opens it again; nothing Go sends closes what
/// is being read. Every feed is taken in (`takeIn`); only a brief on screen
/// follows it (`follow`), so one opened and closed unseen is shown closed.
public struct ShortBriefRest: Equatable, Sendable {
    private var isOpen = false
    /// The last `restOpen` taken in: only its change to true opens the rest by itself.
    private var followed = false
    /// The owner closed the rest while the brief was emptied (`isEmptied`); forgotten once it is not.
    private var closedWhileEmptied = false

    public init() {}

    /// No line is drawn (`drawnLines`: an app may hold back one whose record
    /// it knows is closed) and there is no sentence: the rest is all there is
    /// to show.
    public static func isEmptied(_ short: ShortBrief, drawnLines: Int) -> Bool {
        drawnLines == 0 && !short.restOpen && ShortBriefText.sentence(short) == nil
    }

    /// The full brief is drawn. An emptied brief shows it whatever the fold,
    /// which stays as it was for the next feed.
    public func isOpen(_ short: ShortBrief, emptied: Bool = false) -> Bool {
        emptied ? !closedWhileEmptied : isOpen || (short.restOpen && !followed)
    }

    /// The brief is on screen with this `restOpen`: what it opened stays open.
    public mutating func follow(_ short: ShortBrief) {
        isOpen = isOpen(short)
        followed = short.restOpen
    }

    /// Takes in a feed's `restOpen`, on screen or not: a false is remembered,
    /// so the next true is a change; nothing is opened for good here.
    public mutating func takeIn(_ short: ShortBrief) {
        if !short.restOpen { followed = false }
    }

    /// The brief became emptied, or has a line or a sentence again.
    public mutating func emptiedChanged() {
        closedWhileEmptied = false
    }

    /// The owner's press on "What else happened".
    public mutating func toggle(_ short: ShortBrief, emptied: Bool = false) {
        if emptied {
            closedWhileEmptied.toggle()
            return
        }
        let wasOpen = isOpen(short)
        followed = short.restOpen
        isOpen = !wasOpen
    }

    /// A link that promised the full brief or the plan: open, whatever the
    /// feed says, and before it is read too.
    public mutating func open() {
        isOpen = true
        closedWhileEmptied = false
    }
}
