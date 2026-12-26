import Foundation
import WatchtowerHostedRelay
import XCTest
@testable import WatchtowerMobile

/// An account the relay gave no answer about (board #1752, ask #1954): nothing sells and nothing says Relay is on, a
/// purchase the relay entitled is never sold again, and **Retry** (`recheck()`) is the foreground's claim-aware pass.
@MainActor
final class RelayAccountCenterUnknownTests: XCTestCase {
    private func registeredBed() async throws -> (AccountBed, UUID) {
        let bed = AccountBed()
        let token = try await bed.register()
        return (bed, token)
    }

    private func started(_ bed: AccountBed) async -> RelayAccountCenter {
        let center = bed.makeCenter()
        center.start()
        await center.foreground()?.value
        return center
    }

    /// The next foreground's pass, a minute later.
    private func foreground(_ center: RelayAccountCenter, _ bed: AccountBed) async {
        bed.clock.advance(by: .seconds(61))
        await center.foreground()?.value
    }

    private func paying(_ bed: AccountBed, _ token: UUID) async throws {
        try await bed.fake.setEntitlement(accountID: token.uuidString.lowercased(), state: "active", for: .seconds(86_400 * 30))
    }

    private func targets(on bed: AccountBed) -> (relay: FakeLapseTarget, cloud: FakeLapseTarget) {
        let relay = FakeLapseTarget(isOnRelay: true)
        let cloud = FakeLapseTarget(isOnRelay: false)
        bed.targets = [relay, cloud]
        return (relay, cloud)
    }

    private func screen(_ center: RelayAccountCenter, product: RelayProduct? = nil) -> RelaySubscriptionModel {
        RelaySubscriptionModel(
            purchase: center.purchase, unconfirmed: center.unconfirmed, phase: center.phase,
            config: RelayConfig(origin: nil), product: product ?? center.product, updateRequired: center.updateRequired,
            entitlementPending: center.pendingEntitlementSince != nil
        )
    }

    private let price = RelayProduct(id: "relay", displayPrice: "$4.99")

    /// #1752: the relay took the purchase and the read after it failed. The row is finished, so `unconfirmed` holds nothing:
    /// the press says it is subscribed (S26), across a close and a reopen, until an answer settles it.
    func testAnEntitledPurchaseWhoseReadFailsIsBoughtNotConfirmed() async throws {
        let (bed, token) = try await registeredBed()
        let center = await started(bed)
        let row = bed.row(token: token)
        bed.sell(row)
        bed.fake.failNext("getAccountState", with: .unspecified)

        await center.buy()

        XCTAssertEqual(bed.store.finished, [row])
        XCTAssertNil(center.unconfirmed)
        XCTAssertEqual(center.phase, .unknown)
        XCTAssertEqual(center.purchase, .boughtNotConfirmed)
        XCTAssertEqual(screen(center, product: price).primary?.action, .refreshAccount, "S26 of an entitlement only checks the account")
        center.screenClosed()
        await center.loadProduct()
        XCTAssertEqual(center.purchase, .boughtNotConfirmed, "reopened, it is still S26")

        await center.recheck()
        XCTAssertEqual(center.phase, .paying(grace: false, macs: []))
        XCTAssertEqual(screen(center).primary?.action, .done)
        XCTAssertNil(center.pendingEntitlementSince)
    }

    /// An entitled press whose read failed: S26 pending, with a price loaded.
    private func pendingS26(_ bed: AccountBed, _ token: UUID) async -> RelayAccountCenter {
        bed.store.productResult = price
        let center = await started(bed)
        await center.loadProduct()
        bed.sell(bed.row(token: token))
        bed.fake.failNext("getAccountState", with: .unspecified)
        await center.buy()
        XCTAssertEqual(center.purchase, .boughtNotConfirmed)
        XCTAssertNotNil(center.pendingEntitlementSince)
        return center
    }

    /// The deletion's wipe while S26 is up: the latch and the purchase's outcome were the wiped account's; the
    /// subscription screen offers the price.
    func testTheWipeSettlesAPendingEntitlement() async throws {
        let (bed, token) = try await registeredBed()
        let center = await pendingS26(bed, token)
        center.accountWasWiped()
        XCTAssertNil(center.pendingEntitlementSince)
        XCTAssertEqual(center.purchase, .ready(price))
    }

    /// Review round 3: a move control while S26 is up. The relay's answer stands: the price, the Macs lapse, S26 goes.
    func testAMoveControlSettlesAPendingEntitlement() async throws {
        let (bed, token) = try await registeredBed()
        let center = await pendingS26(bed, token)
        let macs = targets(on: bed)

        bed.emit(.control(kind: .subscriptionMoved, detail: ""))
        try await bed.until("the move and its lapse") { center.phase == .moved && macs.relay.lapses == 1 }

        XCTAssertEqual(center.phase, .moved)
        XCTAssertEqual(center.purchase, .ready(price))
        XCTAssertNil(center.pendingEntitlementSince)
    }

    /// Review round 3: a later read answers free while S26 is up: the price, S26 goes.
    func testALaterFreeAnswerSettlesAPendingEntitlement() async throws {
        let (bed, token) = try await registeredBed()
        let center = await pendingS26(bed, token)
        try await bed.fake.setEntitlement(accountID: token.uuidString.lowercased(), state: "expired", for: .zero)

        await center.refresh()

        XCTAssertEqual(center.phase, .free(ended: true))
        XCTAssertEqual(center.purchase, .ready(price))
        XCTAssertNil(center.pendingEntitlementSince)
    }

    /// Review round 3: S26's **Try Again** whose read a newer one overtook, the newer still out: S26 stays.
    func testATryAgainOvertakenStaysS26() async throws {
        let (bed, token) = try await registeredBed()
        let center = await pendingS26(bed, token)
        bed.http.holdReads()
        let tryAgain = Task { await center.retryConfirm() }
        try await bed.until("the Try Again's read in flight") { bed.http.heldReads == 1 }
        let newer = Task { await center.refresh() }
        try await bed.until("the newer read in flight") { bed.http.heldReads == 2 }

        bed.http.releaseFirstRead()
        await tryAgain.value
        XCTAssertEqual(center.purchase, .boughtNotConfirmed)

        bed.http.releaseReads()
        await newer.value
        XCTAssertEqual(center.purchase, .done)
        XCTAssertNil(center.pendingEntitlementSince)
    }

    /// Review round 3: settled to Done, then a free answer: the price, and nothing pending brings S26 back.
    func testASettledEntitlementLeavesNothingPending() async throws {
        let (bed, token) = try await registeredBed()
        let center = await pendingS26(bed, token)
        await center.recheck()
        XCTAssertEqual(center.purchase, .done)
        try await bed.fake.setEntitlement(accountID: token.uuidString.lowercased(), state: "expired", for: .zero)

        await center.refresh()
        XCTAssertEqual(center.purchase, .ready(price))
        bed.fake.failNext("getAccountState", with: .unspecified)
        await center.refresh()
        center.screenClosed()
        await center.loadProduct()

        XCTAssertNil(center.pendingEntitlementSince)
        XCTAssertEqual(center.purchase, .ready(price))
    }

    /// Review round 1: a newer read overtook the press's read. The press is not done and sells nothing; the newer paying
    /// answer settles it.
    func testAnEntitledPurchaseWhoseReadIsOvertakenSellsNothing() async throws {
        let (bed, token) = try await registeredBed()
        let center = await started(bed)
        await center.loadProduct()
        bed.sell(bed.row(token: token))
        bed.http.holdReads()
        let buy = Task { await center.buy() }
        try await bed.until("the press's read in flight") { bed.http.heldReads == 1 }
        let newer = Task { await center.refresh() }
        try await bed.until("the newer read in flight") { bed.http.heldReads == 2 }

        bed.http.releaseFirstRead()
        await buy.value
        XCTAssertEqual(center.purchase, .boughtNotConfirmed)
        XCTAssertNotEqual(screen(center).primary?.action, .subscribe)
        center.screenClosed()
        await center.loadProduct()
        XCTAssertEqual(center.purchase, .boughtNotConfirmed, "closed and reopened before the newer read: still S26")

        bed.http.releaseReads()
        await newer.value
        XCTAssertEqual(center.purchase, .done)
    }

    /// Review round 2: the relay took the purchase and the read after it answered free (a race on the relay). The relay's
    /// answer stands, as on the card and for the Macs: the press ends on the price.
    func testAnEntitledPurchaseWhoseReadSaysFreeEndsOnThePrice() async throws {
        let (bed, token) = try await registeredBed()
        bed.store.productResult = price
        let center = await started(bed)
        await center.loadProduct()
        bed.sell(bed.row(token: token))
        bed.http.holdReads()
        let buy = Task { await center.buy() }
        try await bed.until("the press's read in flight") { bed.http.heldReads == 1 }
        try await bed.fake.setEntitlement(accountID: token.uuidString.lowercased(), state: "expired", for: .zero)

        bed.http.releaseReads()
        await buy.value

        XCTAssertEqual(center.phase, .free(ended: true))
        XCTAssertEqual(center.purchase, .ready(price))
    }

    /// Review round 2: S26 after an entitled submit only checks the account again. Its **Try Again** sends no other row as
    /// a press, a row refused in this launch included.
    func testTryAgainAfterAnEntitledSubmitSendsNoOtherRow() async throws {
        let (bed, token) = try await registeredBed()
        let refusedRow = bed.row(id: 3, original: "3000", token: token)
        bed.store.unfinishedResult = [refusedRow]
        bed.fake.failNext("submitTransaction", with: .invalidTransaction)
        let center = await started(bed)
        XCTAssertEqual(bed.submitted, [refusedRow.jws], "the pass sent it once and the relay refused it")

        let row = bed.row(token: token)
        bed.sell(row)
        bed.store.unfinishedResult = [row, refusedRow]
        bed.fake.failNext("getAccountState", with: .unspecified)
        await center.buy()
        XCTAssertEqual(center.purchase, .boughtNotConfirmed)

        await center.retryConfirm()

        XCTAssertEqual(bed.submitted, [refusedRow.jws, row.jws], "only the press's own row, once")
        XCTAssertEqual(center.phase, .paying(grace: false, macs: []))
        XCTAssertEqual(center.purchase, .done)
    }

    /// Review round 2: a move control on a Done screen: it no longer says Relay is on.
    func testAMoveControlEndsADoneScreen() async throws {
        let (bed, token) = try await registeredBed()
        let center = await started(bed)
        bed.sell(bed.row(token: token))
        await center.buy()
        XCTAssertEqual(center.purchase, .done)

        bed.emit(.control(kind: .subscriptionMoved, detail: ""))
        try await bed.until("the move") { center.phase == .moved }

        XCTAssertNotEqual(center.purchase, .done)
        XCTAssertNotEqual(screen(center).primary?.action, .done)
    }

    /// Review round 2: **Retry** joining a pass whose read then fails reads once more, so a press of it is never a no-op.
    func testRecheckJoiningAFailedPassReadsAgain() async throws {
        let (bed, token) = try await registeredBed()
        try await paying(bed, token)
        let center = bed.makeCenter()
        center.start()
        bed.http.holdReads()
        let pass = center.foreground()
        try await bed.until("the pass's read in flight") { bed.http.heldReads == 1 }
        let recheck = Task { await center.recheck() }
        try await bed.until("Retry joined the pass") { center.passJoins == 1 }
        bed.fake.failNext("getAccountState", with: .unspecified)
        bed.http.releaseReads()
        await pass?.value
        await recheck.value

        XCTAssertEqual(center.phase, .paying(grace: false, macs: []))
        XCTAssertEqual(bed.reads, 2, "the joined pass's failed read, then one more")
    }

    /// Review round 1: **Retry** is the foreground's pass, so a renewal a failed pass left unsent goes before the answer
    /// of the old period is applied: no Subscribe and no lapse over a period Apple renewed.
    func testRecheckSendsAnUnsentRenewalBeforeItsAnswer() async throws {
        let (bed, token) = try await registeredBed()
        try await paying(bed, token)
        let macs = targets(on: bed)
        let center = await started(bed)
        try await bed.fake.setEntitlement(accountID: token.uuidString.lowercased(), state: "expired", for: .zero)
        let renewal = bed.row(id: 2, token: token, renewal: true)
        bed.store.unfinishedResult = [renewal]
        bed.fake.failNext("getAccountState", with: .unspecified)
        await foreground(center, bed)
        XCTAssertEqual(center.phase, .unknown)
        XCTAssertEqual(bed.submitted, [], "a failed read sends nothing")
        let before = bed.ops.count

        await center.recheck()

        XCTAssertEqual(Array(bed.ops.dropFirst(before)), ["getAccountState", "submitTransaction", "getAccountState"])
        XCTAssertEqual(bed.submitted, [renewal.jws])
        XCTAssertEqual(center.phase, .paying(grace: false, macs: []))
        XCTAssertEqual(macs.relay.lapses, 0, "the old period's answer waited behind the renewal")
    }

    /// Review round 1: a Keychain locked at launch left the account unknown with nothing running; **Retry** looks again.
    func testRecheckRetriesAStartThatCouldNotReadTheIdentity() async throws {
        let (bed, token) = try await registeredBed()
        try await paying(bed, token)
        bed.identityLocked = true
        let center = bed.makeCenter()
        center.start()
        XCTAssertEqual(center.phase, .unknown)
        await center.recheck()
        XCTAssertEqual(center.phase, .unknown, "still locked: nothing runs")

        bed.identityLocked = false
        await center.recheck()
        XCTAssertEqual(center.phase, .paying(grace: false, macs: []))
    }

    /// Review round 1: a Done screen follows a later answer. Not paying any more, it is no longer "Relay is on".
    func testADoneFollowsALaterAnswer() async throws {
        let (bed, token) = try await registeredBed()
        let center = await started(bed)
        bed.sell(bed.row(token: token))
        await center.buy()
        XCTAssertEqual(center.purchase, .done)

        await center.recheck()
        XCTAssertEqual(center.purchase, .done, "still paying")

        bed.store.unfinishedResult = []
        try await bed.fake.setEntitlement(accountID: token.uuidString.lowercased(), state: "expired", for: .zero)
        await center.recheck()
        XCTAssertEqual(center.phase, .free(ended: true))
        XCTAssertNotEqual(center.purchase, .done)
        XCTAssertNotEqual(screen(center).primary?.action, .done)
    }

    // MARK: - Review round 4

    /// A move control while the entitled press's row is being finished: the move is the later answer and settles the
    /// entitlement, so no S26 shows on a moved phone when the press's own read then fails.
    func testAMoveDuringTheFinishIsTheLaterAnswer() async throws {
        let (bed, token) = try await registeredBed()
        bed.store.productResult = price
        let center = await started(bed)
        await center.loadProduct()
        bed.sell(bed.row(token: token))
        bed.store.parkFinish()
        bed.fake.failNext("getAccountState", with: .unspecified)
        let buy = Task { await center.buy() }
        try await bed.until("the finish parked") { bed.store.finishIsParked }

        bed.emit(.control(kind: .subscriptionMoved, detail: ""))
        try await bed.until("the move") { center.phase == .moved }
        bed.store.releaseFinish()
        await buy.value

        XCTAssertNil(center.pendingEntitlementSince)
        XCTAssertEqual(center.purchase, .ready(price))
    }

    /// An Ask to Buy approved and entitled whose read fails: S26 pending, never "Waiting for approval", and the next answer
    /// settles it.
    func testAnApprovedPurchaseWhoseReadFailsIsPendingS26() async throws {
        let (bed, token) = try await registeredBed()
        let center = await started(bed)
        bed.store.purchaseResult = .pending
        await center.buy()
        XCTAssertEqual(center.purchase, .pending)

        bed.fake.failNext("getAccountState", with: .unspecified)
        bed.store.emit(bed.row(token: token))
        try await bed.until("the approval's answer") { center.purchase == .boughtNotConfirmed }
        XCTAssertNotNil(center.pendingEntitlementSince)

        await center.refresh()
        XCTAssertEqual(center.purchase, .done)
        XCTAssertNil(center.pendingEntitlementSince)
    }

    /// A Restore started over a pending S26, a move control during the App Store's prompt, then Cancel: nothing is
    /// pending any more, so the press ends on the answer, not the stale S26.
    func testACancelledRestoreAfterTheEntitlementSettledEndsOnTheAnswer() async throws {
        let (bed, token) = try await registeredBed()
        let center = await pendingS26(bed, token)
        bed.store.parkRestore()
        bed.store.restoreError = RelayStoreError.cancelled
        let restore = Task { await center.restore() }
        try await bed.until("the prompt") { bed.store.restoreIsParked }

        bed.emit(.control(kind: .subscriptionMoved, detail: ""))
        try await bed.until("the move") { center.phase == .moved }
        bed.store.releaseRestore()
        await restore.value

        XCTAssertEqual(center.purchase, .ready(price))
    }

    /// While the first read is out (`.checking`) nothing sells: the screen offers no **Subscribe** until it answers.
    func testNothingSellsWhileTheFirstReadIsOut() async throws {
        let (bed, _) = try await registeredBed()
        bed.store.productResult = price
        let center = bed.makeCenter()
        center.start()
        bed.http.holdReads()
        let pass = center.foreground()
        try await bed.until("the first read in flight") { bed.http.heldReads == 1 }
        await center.loadProduct()
        XCTAssertEqual(center.phase, .checking)
        XCTAssertEqual(center.purchase, .ready(price))
        XCTAssertEqual(screen(center).primary, RelaySubscriptionModel.Button(title: "Checking your subscription…", action: nil))

        bed.http.releaseReads()
        await pass?.value
        XCTAssertEqual(screen(center).primary?.action, .subscribe)
    }

    // MARK: - Review round 5

    /// A Buy whose row an automatic submit is already sending joins that flight: its entitlement is marked as the press's
    /// own, so a read overtaken before the newer one lands shows S26, not **Subscribe** right after the charge.
    func testAPressJoiningAnAutomaticSubmitIsPending() async throws {
        let (bed, token) = try await registeredBed()
        bed.store.productResult = price
        let row = bed.row(token: token)
        bed.store.unfinishedResult = [row]
        bed.http.hold(row.jws)
        let center = bed.makeCenter()
        center.start()
        await center.loadProduct()
        let pass = center.foreground()
        try await bed.until("the automatic submit in flight") { bed.http.isHolding(row.jws) }

        bed.store.purchaseResult = .purchased(row)
        bed.http.holdReads()
        let buy = Task { await center.buy() }
        try await bed.until("the press joined") { center.purchase == .confirming }
        bed.http.release(row.jws)
        try await bed.until("both reads out") { bed.http.heldReads == 2 }
        let newer = Task { await center.refresh() }
        try await bed.until("the newer read out") { bed.http.heldReads == 3 }

        bed.http.releaseFirstRead()
        bed.http.releaseFirstRead()
        await buy.value
        XCTAssertEqual(center.purchase, .boughtNotConfirmed)
        XCTAssertNotEqual(screen(center).primary?.action, .subscribe)

        bed.http.releaseReads()
        await newer.value
        await pass?.value
        XCTAssertEqual(center.purchase, .done)
        XCTAssertNil(center.pendingEntitlementSince)
    }

    /// A Restore from a pending S26 that found nothing: closing and reopening shows S26 again, as the marker says.
    func testAPendingEntitlementOutlivesALaterPressOnClose() async throws {
        let (bed, token) = try await registeredBed()
        let center = await pendingS26(bed, token)
        bed.store.restoreResult = nil
        await center.restore()
        XCTAssertEqual(center.purchase, .noSubscriptionFound)

        center.screenClosed()
        await center.loadProduct()

        XCTAssertEqual(center.purchase, .boughtNotConfirmed)
    }

    /// An approved Ask to Buy the relay refuses ends on the press's refusal.
    func testAnApprovedPurchaseRefusedShowsTheRefusal() async throws {
        let (bed, token) = try await registeredBed()
        let center = await started(bed)
        bed.store.purchaseResult = .pending
        await center.buy()
        bed.fake.failNext("submitTransaction", with: .invalidTransaction)

        bed.store.emit(bed.row(token: token))
        try await bed.until("the approval's answer") { center.purchase == .refused }

        XCTAssertEqual(center.unconfirmed, .refused)
        XCTAssertNil(center.pendingEntitlementSince)
    }

    /// An approved Ask to Buy that does not reach the relay ends on S26, not pending: its row stays unfinished.
    func testAnApprovedPurchaseNotReachedIsS26() async throws {
        let (bed, token) = try await registeredBed()
        let center = await started(bed)
        bed.store.purchaseResult = .pending
        await center.buy()
        let row = bed.row(token: token)
        bed.store.unfinishedResult = [row]
        bed.fake.crash()

        bed.store.emit(row)
        try await bed.until("the approval's answer") { center.purchase == .boughtNotConfirmed }

        XCTAssertEqual(center.unconfirmed, .notReached)
        XCTAssertNil(center.pendingEntitlementSince)
        XCTAssertEqual(bed.store.finished, [])
    }

    // MARK: - Review round 6

    /// S26 over a stale free phase, then a Restore that finds nothing: the screen stays open and never sells; a later
    /// paying answer is Done.
    func testARestoreFromAPendingS26NeverSells() async throws {
        let (bed, token) = try await registeredBed()
        bed.store.productResult = price
        let center = await started(bed)
        await center.loadProduct()
        bed.sell(bed.row(token: token))
        bed.http.holdReads()
        let buy = Task { await center.buy() }
        try await bed.until("the press's read in flight") { bed.http.heldReads == 1 }
        let newer = Task { await center.refresh() }
        try await bed.until("the newer read in flight") { bed.http.heldReads == 2 }
        bed.http.releaseFirstRead()
        await buy.value
        XCTAssertEqual(center.phase, .free(ended: false))
        XCTAssertNotNil(center.pendingEntitlementSince)

        bed.store.restoreResult = nil
        await center.restore()
        XCTAssertEqual(center.purchase, .noSubscriptionFound)
        XCTAssertNotEqual(screen(center).primary?.action, .subscribe)
        XCTAssertEqual(screen(center).primary?.action, .refreshAccount)

        bed.http.releaseReads()
        await newer.value
        XCTAssertEqual(screen(center).primary?.action, .done)
    }
}
