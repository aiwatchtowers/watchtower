/// The pasteboard the Prepare sheet's Copy writes the recovery phrase to
/// (spec §5.8): marked concealed, so clipboard managers skip it. The app's
/// implementation writes `NSPasteboard.general` and has no timer: the
/// two-minute clear is `DatabaseRecoveryCenter`'s.
@MainActor
package protocol ConcealedPasteboard {
    /// Writes `string` marked concealed; the change count after the write.
    func write(_ string: String) -> Int
    /// The pasteboard's change count now.
    var changeCount: Int { get }
    /// Empties the pasteboard.
    func clear()
}
