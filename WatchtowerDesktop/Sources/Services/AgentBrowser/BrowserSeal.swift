import Foundation

/// A step of a connect run that only the owner can do: what the page shows meanwhile (a
/// new secret, say) never reaches the agent.
///
/// While the browser is sealed the owner has the wheel, and nothing but `unseal` gives it
/// back. No command is answered with anything but the refusal, a command that ran when
/// the seal fell included: it is refused at once, and stops at its next look at the
/// browser. That holds after the unseal too, for `cuts` stays counted.
extension BrowserInstance {
    static let sealed = BrowserWire.Failure(.ownerWheel, "the owner is doing a step only they can do")

    var isSealed: Bool { wheel.isSealed }

    /// What the agent began in the page stops first, while the wheel still says whose it
    /// is: nothing of it may go where only the owner may.
    func seal() {
        guard closed == nil, !isSealed else { return }
        (boundary as? BrowserBoundary)?.startOwnersStep()
        wheel.isSealed = true
        wheel.hold()
        cut(Self.sealed)
    }

    /// In this order: the page and all that ran in it end, a text takes its place, the
    /// flag goes, the wheel returns. The cookies stay. False when the page cannot be
    /// ended: the seal stays then, and the browser has to be closed.
    func unseal() -> Bool {
        guard closed == nil, isSealed else { return true }
        popup?.close()
        guard let boundary = boundary as? BrowserBoundary, boundary.endOwnersStep() else { return false }
        forgetPage()
        wheel.isSealed = false
        // An open one has lost its page; its wheel goes back with it.
        endSignin(.cancelled)
        // The last page of a run that is over stays with the owner.
        if !wheel.isRetired { wheel.giveBack() }
        return true
    }

    /// The run is over: its browser stays open for the owner alone.
    func retire(_ why: BrowserWire.Failure) {
        guard closed == nil, !wheel.isRetired else { return }
        wheel.isRetired = true
        wheel.takeOver()
        // The page stays: the wheel is the owner's.
        forgetSignin()
        cut(why)
    }

    /// Throws when the calls of `count` were cut off.
    func checkCut(_ count: Int) throws {
        if cuts != count, let cutReason { throw cutReason }
    }
}
