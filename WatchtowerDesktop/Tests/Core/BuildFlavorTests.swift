@testable import WatchtowerCore
import XCTest

/// Go's `publicBuild` twin: only the flavorless build is the public one;
/// dev (the one flavor left, #1988) and any hand-set flavor are not.
final class BuildFlavorTests: XCTestCase {
    func testOnlyTheFlavorlessBuildIsPublic() {
        XCTAssertTrue(BuildFlavor.isPublic(""))
        XCTAssertFalse(BuildFlavor.isPublic("dev"))
        XCTAssertFalse(BuildFlavor.isPublic("corp"))
    }
}
