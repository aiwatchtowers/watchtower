import Foundation
import WatchtowerSync

/// Who links an iCloud code: the Mac's owner (from the code) and this phone's Apple ID.
struct ICloudLinker {
    let ownerUser: String
    let userRecordName: String

    /// The owner links through the private database.
    var isOwner: Bool { userRecordName == ownerUser }

    /// Step 3's precondition: the owner, or another Apple ID with both share URLs in the code.
    func canLink(_ payload: LinkPayload) -> Bool {
        isOwner || (payload.dataShare.flatMap(URL.init(string:)) != nil && payload.relayShare.flatMap(URL.init(string:)) != nil)
    }
}

/// Step 2's answer for one attempt: who links, or why iCloud cannot.
enum ICloudLinkCheck {
    case ready(ICloudLinker)
    case cannot(LinkFailure)

    func canLink(_ payload: LinkPayload) -> Bool {
        guard case let .ready(linker) = self else { return false }
        return linker.canLink(payload)
    }
}
