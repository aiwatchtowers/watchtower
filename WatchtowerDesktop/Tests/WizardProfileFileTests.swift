import XCTest
import WatchtowerCore
@testable import WatchtowerDesktop

/// **Save…** for the IT profile (Publish and Invite share it): an old
/// problem line goes before the new profile is made, and the run's own
/// outcome is what stays.
@MainActor
final class WizardProfileFileTests: XCTestCase {
    func testClearsTheOldProblemBeforeMakingTheProfile() async {
        var problems: [String?] = ["an old failure"]
        var shownWhileMaking: String??
        await WizardProfileFile.save(fileName: "Acme-Watchtower.mobileconfig", problem: { problems.append($0) }, make: {
            shownWhileMaking = problems.last
            return Data("<plist/>".utf8)
        }, place: { _, _ in nil })
        XCTAssertEqual(shownWhileMaking, .some(nil), "the old line is gone while the profile is made")
        XCTAssertEqual(problems.last, .some(nil), "saved: no problem line")
    }

    func testNoProfileIsTheFailedLine() async {
        var problem: String?
        var placed = false
        await WizardProfileFile.save(fileName: "x", problem: { problem = $0 }, make: { nil }, place: { _, _ in
            placed = true
            return nil
        })
        XCTAssertEqual(problem, CompanySetupWizardModel.profileFailed)
        XCTAssertFalse(placed, "nothing to place")
    }

    func testPlaceFailureIsShownWithTheFileName() async {
        var problem: String?
        var name = ""
        await WizardProfileFile.save(fileName: "Acme-Watchtower.mobileconfig", problem: { problem = $0 },
                                     make: { Data("<plist/>".utf8) }, place: { _, fileName in
                                         name = fileName
                                         return "disk full"
                                     })
        XCTAssertEqual(name, "Acme-Watchtower.mobileconfig")
        XCTAssertEqual(problem, "disk full")
    }
}
