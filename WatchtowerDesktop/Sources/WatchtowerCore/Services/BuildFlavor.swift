import Foundation

/// The build profile's flavor: `WTBuildFlavor` in Info.plist, stamped by
/// build-app.sh from BUILD_FLAVOR (absent on the public build, "dev" on a
/// dev build — the only flavor left since #1988).
package enum BuildFlavor {
    /// This app's flavor ("" on the public build).
    package static var bundle: String {
        (Bundle.main.object(forInfoDictionaryKey: "WTBuildFlavor") as? String) ?? ""
    }

    /// The public release build: no flavor. The one question the Desktop asks
    /// of the flavor — is this the build whose baked OAuth clients are
    /// Watchtower's shared apps and whose update feed is the public release?
    /// A dev build bakes the developer's own clients and must never take the
    /// public feed, so it is not public. Go's twin is `cmd.publicBuild`.
    ///
    /// "Is this a corp build?" is a different question with a different
    /// answer for dev (the diagnostics report and the hub heartbeat call dev
    /// the default build); nothing on the Desktop asks it.
    package static func isPublic(_ flavor: String) -> Bool {
        flavor.isEmpty
    }
}
