import Foundation
@testable import WatchtowerKit
import XCTest

/// Who approves, as the setup record and the session record carry it.
@MainActor
final class WatchmanSetupTests: XCTestCase {
    func testDecodesReviews() throws {
        let setup = try WatchmanSetup.decode(payload: WatchmanTestPhone.payload(
            reviews: ["me", nil, "watchman"], reviewPreFill: ["me", "watchman", "watchman"], reviewHint: "As last saved"))
        let reviews = try XCTUnwrap(setup.reviews)
        XCTAssertEqual(reviews[.design], WatchmanReview(value: .me, isProjectValue: true, preFill: .me))
        XCTAssertEqual(reviews[.spec], WatchmanReview(value: .watchman, isProjectValue: false, preFill: .watchman),
                       "an unset one carries the default and the pre-fill")
        XCTAssertEqual(reviews[.plan], WatchmanReview(value: .watchman, isProjectValue: true, preFill: .watchman))
        XCTAssertEqual(reviews.hint, "As last saved")
        XCTAssertEqual(reviews.unset, [.spec])
        XCTAssertEqual(setup.autoMerge, .all, "the merge setting beside them still reads")
    }

    /// A hub that does not send them yet: the record still reads, and there is nothing to show for them.
    func testRecordWithoutReviews() throws {
        let setup = try WatchmanSetup.decode(payload: WatchmanTestPhone.payload())
        XCTAssertNil(setup.reviews)
        XCTAssertEqual(setup.autoMerge, .all)
    }

    /// As in Go: a value this build does not know is the owner's.
    func testUnknownValueReadsAsMe() throws {
        let setup = try WatchmanSetup.decode(payload: Data("""
        {"goal":"","watchman":{"settings":{"auto_merge":{"value":"all","source":"default"},
        "review_design":{"value":"sometimes","source":"project"},"review_spec":{"value":"watchman","source":"project"},
        "review_plan":{"value":"","source":"default"}},"armed":false,
        "review_pre_fill":{"design":"sometimes","spec":"watchman","plan":"","hint":""}}}
        """.utf8))
        let reviews = try XCTUnwrap(setup.reviews)
        XCTAssertEqual(reviews[.design], WatchmanReview(value: .me, isProjectValue: true, preFill: .me))
        XCTAssertEqual(reviews[.spec].value, .watchman)
        XCTAssertEqual(reviews[.plan], WatchmanReview(value: .me, isProjectValue: false, preFill: .me))

        let session = try WatchmanSession.decode(payload: Data("""
        {"session_id":1,"target_id":0,"armed":false,"merging":{"value":"all","source":"default"},
        "reviews":{"design":{"value":"x","source":"project","pre_fill":"x"},"spec":{"value":"watchman","source":"default","pre_fill":"y"},
        "plan":{"value":"watchman","source":"project","pre_fill":"watchman"}},"reviews_hint":""}
        """.utf8))
        let fromSession = try XCTUnwrap(session.reviews)
        XCTAssertEqual(fromSession[.design], WatchmanReview(value: .me, isProjectValue: true, preFill: .me))
        XCTAssertEqual(fromSession[.spec], WatchmanReview(value: .watchman, isProjectValue: false, preFill: .me))
        XCTAssertEqual(fromSession.unset, [.spec])
    }

    /// The session record: the three beside merging; an older Mac sends none.
    func testSessionRecordReviews() throws {
        let session = try WatchmanSession.decode(payload: Data("""
        {"session_id":1,"target_id":0,"armed":false,"merging":{"value":"all","source":"default"},
        "reviews":{"design":{"value":"me","source":"project","pre_fill":"me"},"spec":{"value":"watchman","source":"default","pre_fill":"watchman"},
        "plan":{"value":"watchman","source":"default","pre_fill":"me"}},"reviews_hint":"Saved for another project"}
        """.utf8))
        let reviews = try XCTUnwrap(session.reviews)
        XCTAssertEqual(reviews.unset, [.spec, .plan])
        XCTAssertEqual(reviews[.plan].preFill, .me)
        XCTAssertEqual(reviews.hint, "Saved for another project")

        let older = try WatchmanSession.decode(payload: Data(
            #"{"session_id":1,"target_id":0,"armed":false,"merging":{"value":"all","source":"default"}}"#.utf8))
        XCTAssertNil(older.reviews)
        let partial = try WatchmanSession.decode(payload: Data((
            #"{"session_id":1,"target_id":0,"armed":false,"merging":{"value":"all","source":"default"},"#
                + #""reviews":{"design":{"value":"me","source":"project","pre_fill":"me"}}}"#).utf8))
        XCTAssertNil(partial.reviews, "a record missing one of the three tells nothing reliable")
        XCTAssertTrue(partial.reviewsUnreadable, "present but not readable: not an older Mac")
        XCTAssertFalse(older.reviewsUnreadable)
        XCTAssertFalse(session.reviewsUnreadable)
        let malformed = try WatchmanSession.decode(payload: Data((
            #"{"session_id":1,"target_id":0,"armed":false,"merging":{"value":"all","source":"default"},"#
                + #""reviews":"oops"}"#).utf8))
        XCTAssertNil(malformed.reviews)
        XCTAssertTrue(malformed.reviewsUnreadable)
        let null = try WatchmanSession.decode(payload: Data((
            #"{"session_id":1,"target_id":0,"armed":false,"merging":{"value":"all","source":"default"},"#
                + #""reviews":null}"#).utf8))
        XCTAssertFalse(null.reviewsUnreadable, "null is no reviews, as from an older Mac")
        let unknownSource = try WatchmanSession.decode(payload: Data((
            #"{"session_id":1,"target_id":0,"armed":false,"merging":{"value":"all","source":"default"},"reviews":{"#
                + #""design":{"value":"me","source":"policy","pre_fill":"me"},"#
                + #""spec":{"value":"me","source":"project","pre_fill":"me"},"#
                + #""plan":{"value":"me","source":"project","pre_fill":"me"}}}"#).utf8))
        XCTAssertNil(unknownSource.reviews, "a source this build does not know is not \"unset\"")
        XCTAssertTrue(unknownSource.reviewsUnreadable)
    }

    /// The Mac's eight sentences (WatchmanSetupCopyTests.testApprovalsLine), written out again.
    func testApprovalsLine() {
        func line(_ design: WatchmanReviewer, _ spec: WatchmanReviewer, _ plan: WatchmanReviewer) -> String {
            WatchmanText.approvalsLine([.design: design, .spec: spec, .plan: plan])
        }
        let head = "Approvals on this project: "
        XCTAssertEqual(line(.me, .me, .me), head + "design, spec and plan are yours.")
        XCTAssertEqual(line(.watchman, .watchman, .watchman), head + "Watchman approves designs, specs and plans.")
        XCTAssertEqual(line(.me, .me, .watchman), head + "design and spec are yours; Watchman approves plans.")
        XCTAssertEqual(line(.me, .watchman, .me), head + "design and plan are yours; Watchman approves specs.")
        XCTAssertEqual(line(.watchman, .me, .me), head + "spec and plan are yours; Watchman approves designs.")
        XCTAssertEqual(line(.me, .watchman, .watchman), head + "design is yours; Watchman approves specs and plans.")
        XCTAssertEqual(line(.watchman, .me, .watchman), head + "spec is yours; Watchman approves designs and plans.")
        XCTAssertEqual(line(.watchman, .watchman, .me), head + "plan is yours; Watchman approves designs and specs.")
        XCTAssertEqual(WatchmanText.approvalsLine([:]), head + "design, spec and plan are yours.", "a missing one is yours")
    }
}
