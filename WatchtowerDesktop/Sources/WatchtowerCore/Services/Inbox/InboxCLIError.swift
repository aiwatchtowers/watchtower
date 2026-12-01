import Foundation

/// Why an Inbox message press that runs the CLI (Reply's `inbox reply`)
/// could not run at all.
package enum InboxCLIError: LocalizedError, Equatable {
    /// The `watchtower` binary was not found: inbox rows are written by the CLI.
    case cliUnavailable

    /// How long an inbox CLI call may run; past it the call throws and the
    /// row keeps its error.
    package static let cliTimeout: TimeInterval = 30

    package var errorDescription: String? {
        switch self {
        case .cliUnavailable: "The command line is not available."
        }
    }
}
