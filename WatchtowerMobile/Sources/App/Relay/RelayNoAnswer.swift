import WatchtowerHostedRelay

/// Why a relay call gave no answer to act on, and the words for it. "Couldn't reach Relay" is only for a relay that did not
/// answer: any other failure says what it is, so the owner is not sent to check a connection that works (#3529).
enum RelayNoAnswer: Equatable {
    /// No answer, `UNAVAILABLE` past its retries, or a 5xx.
    case unreachable
    /// App Attest did not vouch for this iPhone: the relay was not asked, or not with a proof.
    case attestation
    /// The relay or App Attest asks for a newer app.
    case updateRequired
    /// The relay answered something else, or this iPhone failed before the call (a locked Keychain, a deletion under way).
    case failed

    /// `error` as the Kit's account and pairing calls throw it: a refusal, or the client's own error they do not map.
    /// A failed registration says its own refusal, else its cause.
    init(_ error: any Error) {
        let registration = error as? RelayRegistrationFailed
        self = switch registration?.refusal ?? registration?.cause ?? error {
        case RelaySubmitRefusal.unreachable, HostedRelayPairing.Refusal.unreachable, HostedRelayError.unreachable,
             HostedRelayError.server(code: .unavailable, _): .unreachable
        case HostedRelayError.undecodable(let status) where (500..<600).contains(status): .unreachable
        case RelaySubmitRefusal.attestationBackoff, HostedRelayPairing.Refusal.attestationBackoff,
             HostedRelayError.attestation(.retryLater), HostedRelayError.attestation(.notSupported): .attestation
        case RelaySubmitRefusal.updateRequired, HostedRelayPairing.Refusal.updateRequired, HostedRelayError.unsupportedVersion,
             HostedRelayError.attestation(.updateRequired): .updateRequired
        default: .failed
        }
    }

    /// The line on the Relay card, the subscription screen and a tower's Connection section.
    var line: String {
        switch self {
        case .unreachable: "Couldn't reach Relay."
        case .attestation: "Couldn't verify this iPhone with Apple. Try again later."
        case .updateRequired: "Update Watchtower to use Relay."
        case .failed: "Something went wrong with Relay. Try again later."
        }
    }

    /// The same reason on the link screen.
    var linkFailure: LinkFailure {
        switch self {
        case .unreachable: .relayUnreachable
        case .attestation: .relayNotVerified
        case .updateRequired: .updateApp
        case .failed: .relayFailed
        }
    }
}
