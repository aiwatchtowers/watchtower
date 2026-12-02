import AppKit
import DesignKit
import SwiftUI
import WatchtowerCore
@testable import WatchtowerDesktop

private typealias Copy = CompanySetupMockCopy

/// The production **Invite colleagues** page (company connections fixes
/// spec §1, #2184) over a model held in each state, wide and narrow, for
/// the `company-invite-*` shots (`docs/design/mockups/company-connections-fixes/`).
/// Sample data only (`Acme`, `example.com`, made-up ids).
@MainActor
enum CompanyInviteShots {
    /// The invitation as Go's `company.Invitation` writes it, on sample values.
    static let invitation = """
    Connect Watchtower to Acme:
    1. No Watchtower yet? Download it: https://github.com/aiwatchtowers/watchtower/releases/latest
    2. Open Watchtower, then open this link: \(Copy.linkValue)
    3. If the link does not open: in Watchtower, Connections → Connect with a company code, paste:
    \(Copy.codeValue)
    Watchtower's app in Slack: slack://app?team=T0ACME&id=A0ACME&tab=about
    """

    static let share = CompanyShare(slug: "acme", company: "Acme", link: Copy.linkValue, code: Copy.codeValue,
                                    invitation: invitation, slackAppLink: "slack://app?team=T0ACME&id=A0ACME&tab=about")

    static var shots: [DesignShot] {
        [
            shot("ready", 720, .ready(share)),
            shot("ready-narrow", 420, .ready(share)),
            shot("loading", 720, .loading),
            shot("failed", 720, .failed(#"no company "acme""#)),
            shot("failed-narrow", 420, .failed(#"no company "acme""#))
        ]
    }

    private static func shot(_ name: String, _ width: CGFloat, _ state: CompanyInviteModel.State) -> DesignShot {
        DesignShot(name: "company-invite-\(name)", size: NSSize(width: width, height: 0)) {
            AnyView(CompanyInvitePage(model: .preview(state))
                .frame(maxWidth: .infinity, alignment: .topLeading)
                .detailBackground())
        }
    }
}
