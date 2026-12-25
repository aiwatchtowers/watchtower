import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

@MainActor
final class RecordingSearchModelTests: XCTestCase {
    private let reads = FakeRecordingReads()
    private let clock = SetClock()
    private let calendar: Calendar = {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = TimeZone(identifier: "UTC") ?? calendar.timeZone
        return calendar
    }()

    private func makeModel() -> RecordingSearchModel {
        RecordingSearchModel(readers: reads.readers, now: { [clock] in clock.now }, calendar: calendar)
    }

    /// A model that has read the archive once.
    private func loadedModel() async -> RecordingSearchModel {
        let model = makeModel()
        await model.refresh()
        return model
    }

    /// Types `text` and waits until the list for it is in.
    private func type(_ text: String, in model: RecordingSearchModel) async {
        model.text = text
        await model.settle()
    }

    private func ids(_ model: RecordingSearchModel) -> [Int64] {
        model.sections.flatMap { $0.rows.map(\.id) }
    }

    private func row(_ id: Int64, in model: RecordingSearchModel) throws -> RecordingSearchModel.Row {
        try XCTUnwrap(model.sections.flatMap(\.rows).first { $0.id == id })
    }

    private func matched(_ place: RecordingPlace?) -> String? {
        place.map { String($0.excerpt.text[$0.excerpt.match]) }
    }

    // MARK: Requests

    func testNothingTypedShowsEveryRecordingNewestFirstByDay() async {
        reads.add(4, title: "Damaged", createdAt: "not a date")
        reads.add(3, title: "Late", createdAt: "2026-05-14T15:00:00Z")
        reads.add(2, title: "Early", createdAt: "2026-05-14T09:00:00Z")
        reads.add(1, title: "Older", createdAt: "2026-05-07T09:00:00Z")
        let model = makeModel()
        XCTAssertEqual(model.state, .loading)
        XCTAssertNil(model.hasRecordings)

        await model.refresh()

        XCTAssertEqual(model.state, .rows)
        XCTAssertEqual(model.hasRecordings, true)
        // A date that cannot be read goes under the oldest day.
        XCTAssertEqual(model.sections.map { $0.rows.map(\.id) }, [[3, 2], [1, 4]])
        XCTAssertEqual(
            model.sections.map(\.label),
            model.sections.map { MeetingListBuilder.label(for: $0.id, calendar: calendar, locale: .current) })
    }

    func testAnEmptyArchiveIsReadAndEmpty() async {
        let model = await loadedModel()
        XCTAssertEqual(model.hasRecordings, false)
        XCTAssertEqual(model.state, .nothingFound)
    }

    func testNewestTextWinsWhenReadsFinishInReverse() async {
        reads.add(1, title: "One", transcript: "the launch")
        reads.add(2, title: "Two", transcript: "the pricing")
        let model = await loadedModel()
        reads.hold("matches:launch")
        reads.hold("matches:pricing")

        let old = Task { await type("launch", in: model) }
        await reads.untilHeld("matches:launch")
        let new = Task { await type("pricing", in: model) }
        await reads.untilHeld("matches:pricing")

        reads.release("matches:pricing")
        await new.value
        XCTAssertEqual(ids(model), [2])
        reads.release("matches:launch")
        await old.value
        XCTAssertEqual(ids(model), [2])
        XCTAssertEqual(model.state, .rows)
    }

    func testClearingTheTextDuringAReadShowsEverything() async {
        reads.add(1, title: "One", transcript: "the launch")
        reads.add(2, title: "Two")
        let model = await loadedModel()
        reads.hold("matches:launch")
        let old = Task { await type("launch", in: model) }
        await reads.untilHeld("matches:launch")

        await type("", in: model)
        XCTAssertEqual(ids(model), [2, 1])
        reads.release("matches:launch")
        await old.value
        XCTAssertEqual(ids(model), [2, 1])
        XCTAssertEqual(model.state, .rows)
    }

    func testTypingDoesNotReadTheFieldsAgain() async {
        reads.add(1, title: "One", notes: "launch")
        let model = await loadedModel()
        for text in ["l", "la", "lau"] { await type(text, in: model) }
        model.filters.only = [.withNotes]
        await model.settle()

        XCTAssertEqual(ids(model), [1])
        XCTAssertEqual(reads.count("list"), 1)
        XCTAssertEqual(reads.count("fields"), 1)
    }

    /// Typing takes over from a refresh, so the refreshed list must still come.
    func testTypingDuringARefreshStillBringsTheNewList() async {
        reads.add(1, title: "Launch one")
        let model = await loadedModel()
        reads.add(2, title: "Launch two")
        reads.hold("list")
        let refresh = Task { await model.refresh() }
        await reads.untilHeld("list")

        await type("launch", in: model)
        XCTAssertEqual(ids(model), [2, 1])
        reads.release("list")
        await refresh.value
        XCTAssertEqual(ids(model), [2, 1])
    }

    func testAnOlderRefreshCannotBringBackADeletedRecording() async {
        reads.add(1, title: "One")
        reads.add(2, title: "Two")
        let model = makeModel()
        reads.hold("list")
        let old = Task { await model.refresh() }
        await reads.untilHeld("list")
        reads.remove(2)

        await model.refresh()
        reads.release("list")
        await old.value
        XCTAssertEqual(ids(model), [1])
        XCTAssertEqual(model.state, .rows)
    }

    /// The refresh takes over from the text read, for the same text.
    func testARefreshDuringATextReadShowsTheNewList() async {
        reads.add(1, title: "One", transcript: "the launch")
        let model = await loadedModel()
        reads.hold("matches:launch")
        let old = Task { await type("launch", in: model) }
        await reads.untilHeld("matches:launch")
        reads.add(2, title: "Two", transcript: "a second launch")

        await model.refresh()
        XCTAssertEqual(ids(model), [2, 1])
        reads.release("matches:launch")
        await old.value
        XCTAssertEqual(ids(model), [2, 1])
        XCTAssertEqual(model.state, .rows)
    }

    // MARK: Failures

    func testTryAgainWithNoRowsShowsLoading() async {
        reads.add(1, title: "One")
        reads.fail("list")
        let model = await loadedModel()
        XCTAssertEqual(model.state, .failed)

        reads.recover()
        reads.hold("list")
        let again = Task { await model.refresh() }
        await reads.untilHeld("list")
        XCTAssertEqual(model.state, .loading)
        reads.release("list")
        await again.value
        XCTAssertEqual(model.state, .rows)
    }

    /// The old rows stay on screen, so the error line stays too until a result.
    func testTryAgainWithRowsKeepsTheError() async {
        reads.add(1, title: "One")
        let model = await loadedModel()
        reads.fail("list")
        await model.refresh()

        reads.recover()
        reads.hold("list")
        let again = Task { await model.refresh() }
        await reads.untilHeld("list")
        XCTAssertEqual(model.state, .failed)
        XCTAssertEqual(ids(model), [1])
        reads.release("list")
        await again.value
        XCTAssertEqual(model.state, .rows)
    }

    /// The 15-second refresh reads behind the error; only Try again shows loading.
    func testAQuietRefreshLeavesTheErrorOnScreen() async {
        reads.add(1, title: "One")
        reads.fail("list")
        let model = await loadedModel()

        reads.hold("list")
        let failing = Task { await model.refresh(quietly: true) }
        await reads.untilHeld("list")
        XCTAssertEqual(model.state, .failed)
        reads.release("list")
        await failing.value
        XCTAssertEqual(model.state, .failed)

        reads.recover()
        reads.hold("list")
        let working = Task { await model.refresh(quietly: true) }
        await reads.untilHeld("list")
        XCTAssertEqual(model.state, .failed)
        reads.release("list")
        await working.value
        XCTAssertEqual(model.state, .rows)
    }

    func testFailedReadKeepsTextAndFiltersThenRecovers() async {
        reads.add(1, title: "Launch", notes: "launch")
        let model = await loadedModel()
        await type("launch", in: model)
        model.filters.only = [.withNotes]
        await model.settle()

        for name in ["list", "fields", "matches:launch"] {
            reads.fail(name)
            await model.refresh()
            XCTAssertEqual(model.state, .failed, name)
            XCTAssertEqual(model.text, "launch")
            XCTAssertEqual(model.filters.only, [.withNotes])

            reads.recover()
            await model.refresh()
            XCTAssertEqual(model.state, .rows, name)
            XCTAssertEqual(ids(model), [1])
        }
    }

    func testAFailedFirstReadIsNotAnEmptyArchive() async {
        reads.fail("list")
        let model = await loadedModel()
        XCTAssertEqual(model.state, .failed)
        XCTAssertNil(model.hasRecordings)
    }

    /// A read cancelled by a newer one ends with an error; that is not a failure.
    func testACancelledReadIsNotAFailure() async {
        reads.throwsWhenCancelled = true
        reads.add(1, title: "One", transcript: "the launch")
        let model = await loadedModel()
        reads.hold("matches:launch")
        reads.hold("matches:pricing")
        let old = Task { await type("launch", in: model) }
        await reads.untilHeld("matches:launch")
        let new = Task { await type("pricing", in: model) }
        await reads.untilHeld("matches:pricing")

        reads.release("matches:launch")
        await old.value
        XCTAssertEqual(model.state, .rows)
        reads.release("matches:pricing")
        await new.value
        XCTAssertEqual(model.state, .nothingFound)
    }

    /// The view's task ends when the tab is left; the reads it asked for finish.
    func testACancelledCallerDoesNotStopTheReads() async {
        reads.throwsWhenCancelled = true
        reads.add(1, title: "One", people: ["Anna Smith"])
        let model = makeModel()
        reads.hold("list")
        reads.hold("people")
        let refresh = Task { await model.refresh() }
        let people = Task { await model.loadPeople() }
        await reads.untilHeld("list")
        await reads.untilHeld("people")
        refresh.cancel()
        people.cancel()
        reads.release("list")
        reads.release("people")
        await refresh.value
        await people.value

        XCTAssertEqual(model.state, .rows)
        XCTAssertEqual(model.people, .names(["Anna Smith"]))
    }

    func testFailedPeopleReadLeavesTheOtherFilters() async {
        reads.add(1, title: "One", notes: "x", people: ["Anna Smith"])
        reads.add(2, title: "Two")
        let model = await loadedModel()
        reads.fail("people")
        await model.loadPeople()
        XCTAssertEqual(model.people, .failed)

        model.filters.only = [.withNotes]
        await model.settle()
        XCTAssertEqual(model.state, .rows)
        XCTAssertEqual(ids(model), [1])

        reads.recover()
        await model.loadPeople()
        XCTAssertEqual(model.people, .names(["Anna Smith"]))
    }

    func testFailedPlaceReadShowsTheRowWithoutIt() async throws {
        reads.add(1, title: "One", transcript: "the launch")
        let model = await loadedModel()
        await type("launch", in: model)
        reads.fail("transcript:1")
        await model.rowAppeared(1)
        XCTAssertNil(try row(1, in: model).place)
        XCTAssertEqual(model.state, .rows)
    }

    // MARK: Filters

    func testFiltersAndTextCombine() async {
        reads.add(1, title: "Launch", notes: "x", people: ["Anna Smith"], createdAt: "2026-05-13T09:00:00Z")
        reads.add(2, title: "Launch", people: ["Anna Smith"], createdAt: "2026-05-13T09:00:00Z")
        reads.add(3, title: "Launch", notes: "x", people: ["Bob Lee"], createdAt: "2026-05-13T09:00:00Z")
        reads.add(4, title: "Launch", notes: "x", people: ["Anna Smith"], createdAt: "2026-01-13T09:00:00Z")
        reads.add(5, title: "Pricing", notes: "x", people: ["Anna Smith"], createdAt: "2026-05-13T09:00:00Z")
        let model = await loadedModel()
        await model.loadPeople()

        await type("launch", in: model)
        XCTAssertEqual(ids(model), [3, 2, 1, 4])
        model.filters = RecordingSearchFilters(when: .days30, person: "Anna Smith", only: [.withNotes])
        await model.settle()
        XCTAssertEqual(ids(model), [1])
        await type("", in: model)
        XCTAssertEqual(ids(model), [5, 1])
    }

    /// Each word may be in another place of the recording.
    func testWordsAreFoundInDifferentFields() async {
        reads.add(1, title: "Weekly", transcript: "the launch", people: ["Acme Team"])
        reads.add(2, title: "Weekly", transcript: "the launch")
        reads.add(3, title: "Weekly", people: ["Acme Team"])
        let model = await loadedModel()
        await type("acme launch", in: model)
        XCTAssertEqual(ids(model), [1])
    }

    func testSevenDaysMovesWithTheClock() async {
        reads.add(1, title: "One", createdAt: "2026-05-08T09:00:00Z")
        let model = await loadedModel()
        model.filters.when = .days7
        await model.settle()
        XCTAssertEqual(ids(model), [1])

        clock.now += 24 * 60 * 60
        await model.refresh()
        XCTAssertEqual(ids(model), [])
        XCTAssertEqual(model.state, .nothingFound)
    }

    func testAPersonThatDisappearedKeepsItsChip() async {
        reads.add(1, title: "One", people: ["Anna Smith"])
        let model = await loadedModel()
        await model.loadPeople()
        model.filters.person = "Anna Smith"
        await model.settle()
        XCTAssertEqual(ids(model), [1])

        reads.setPeople(1, ["Anna Jones"])
        await model.refresh(peopleChanged: true)
        await model.settle()
        XCTAssertEqual(model.people, .names(["Anna Jones"]))
        XCTAssertEqual(model.state, .nothingFound)
        let chips = model.filters.chips(calendar: calendar, locale: Locale(identifier: "en_GB"))
        XCTAssertEqual(chips.map(\.label), ["Anna Smith"])

        model.filters = chips[0].removing(from: model.filters)
        await model.settle()
        XCTAssertEqual(ids(model), [1])
    }

    /// The guests changed in the calendar. The 15 s refresh reads them, and the
    /// speakers it does not read stay as they were.
    func testThePersonFilterFollowsTheGuestsOfARefresh() async {
        reads.add(1, title: "Guest", people: ["Anna Smith"])
        reads.add(2, title: "Not yet a guest", people: ["Bob Lee"])
        reads.add(3, title: "Speaker", speakers: ["Anna Smith"], people: ["Bob Lee"])
        let model = await loadedModel()
        await model.loadPeople()
        model.filters.person = "Anna Smith"
        await model.settle()
        XCTAssertEqual(ids(model), [3, 1])

        reads.setPeople(1, ["Bob Lee"])
        reads.setPeople(2, ["Bob Lee", "Anna Smith"])
        reads.setPeople(3, [])
        await model.refresh()
        XCTAssertEqual(ids(model), [3, 2])
        XCTAssertEqual(reads.count("people"), 1)
    }

    // MARK: The open recording

    func testOpenRecordingStaysWhenItsRowIsFilteredOut() async {
        reads.add(1, title: "One")
        let model = await loadedModel()
        model.openRecordingID = 1
        await type("pricing", in: model)
        await model.refresh()
        XCTAssertEqual(model.state, .nothingFound)
        XCTAssertEqual(model.openRecordingID, 1)
    }

    func testOpenRecordingClosesWhenDeleted() async {
        reads.add(1, title: "One")
        reads.add(2, title: "Two")
        let model = await loadedModel()
        model.openRecordingID = 1
        reads.remove(1)
        XCTAssertEqual(model.openRecordingID, 1)
        await model.refresh()
        XCTAssertNil(model.openRecordingID)
        XCTAssertEqual(ids(model), [2])
    }

    func testCloseClearsTextFiltersAndOpenRecording() async {
        reads.add(1, title: "One")
        reads.add(2, title: "Two")
        let model = makeModel()
        model.openRecordingID = 1
        model.open()
        await model.settle()
        XCTAssertTrue(model.isOpen)
        XCTAssertEqual(model.openRecordingID, 1)
        model.filters.only = [.noMeeting]
        await type("one", in: model)
        XCTAssertEqual(ids(model), [1])

        model.close()
        await model.settle()
        XCTAssertFalse(model.isOpen)
        XCTAssertEqual(model.text, "")
        XCTAssertTrue(model.filters.isEmpty)
        XCTAssertNil(model.openRecordingID)
        XCTAssertEqual(ids(model), [2, 1])
    }

    func testCloseDuringAReadDropsItsResult() async {
        reads.add(1, title: "One")
        reads.add(2, title: "Two")
        let model = await loadedModel()
        model.open()
        await model.settle()
        reads.hold("matches:one")
        let typing = Task { await type("one", in: model) }
        await reads.untilHeld("matches:one")
        model.close()
        await model.settle()
        reads.release("matches:one")
        await typing.value
        XCTAssertEqual(ids(model), [2, 1])
        XCTAssertEqual(model.state, .rows)
    }

    func testANewModelStartsClosed() {
        let model = makeModel()
        XCTAssertFalse(model.isOpen)
        XCTAssertEqual(model.text, "")
        XCTAssertTrue(model.filters.isEmpty)
        XCTAssertNil(model.openRecordingID)
        XCTAssertEqual(model.people, .notRead)
        XCTAssertEqual(reads.count("list"), 0)
    }

    // MARK: Rows

    func testTitleMatchAndFirstOtherField() async throws {
        let all = "launch"
        reads.add(1, title: "Acme launch", transcript: all, eventTitle: "Launch sync", notes: all, people: ["Launch Team"])
        reads.add(2, title: "Acme launch", transcript: all, notes: all, people: ["Bob Lee", "Launch Team"])
        reads.add(3, title: "Acme launch", transcript: all, notes: "check the launch banner")
        reads.add(4, title: "Acme launch", transcript: "so the launch moves")
        reads.add(5, title: "Acme launch")
        let model = await loadedModel()
        await type("laun", in: model)
        for id in ids(model) { await model.rowAppeared(id) }

        let first = try row(1, in: model)
        XCTAssertEqual(first.titleMatches.map { String(first.item.title[$0]) }, ["launch"])
        XCTAssertEqual(first.place?.source, .event)
        XCTAssertEqual(first.place?.excerpt.text, "Launch sync")
        XCTAssertEqual(matched(first.place), "Launch")
        XCTAssertEqual(try row(2, in: model).place?.source, .people)
        XCTAssertEqual(try row(2, in: model).place?.excerpt.text, "Bob Lee, Launch Team")
        XCTAssertEqual(try row(3, in: model).place?.source, .notes)
        XCTAssertEqual(try row(4, in: model).place?.source, .transcript)
        XCTAssertEqual(matched(try row(4, in: model).place), "launch")
        XCTAssertNil(try row(5, in: model).place)
        XCTAssertEqual(reads.calls.filter { $0.hasPrefix("transcript:") }, ["transcript:4"])

        await type("", in: model)
        XCTAssertEqual(try row(1, in: model).titleMatches, [])
        XCTAssertNil(try row(1, in: model).place)
    }

    /// A calendar recording is titled as its event; the title is on the row already.
    func testAnEventNamedAsTheRecordingIsNotAPlace() async throws {
        reads.add(1, title: "Acme launch", transcript: "the launch", eventTitle: "Acme launch")
        reads.add(2, title: "Acme launch", transcript: "the launch", eventTitle: "Acme launch", notes: "launch notes")
        reads.add(3, title: "Acme launch", eventTitle: "Acme launch")
        let model = await loadedModel()
        await type("launch", in: model)
        for id in ids(model) { await model.rowAppeared(id) }

        XCTAssertEqual(try row(1, in: model).place?.source, .transcript)
        XCTAssertEqual(try row(2, in: model).place?.source, .notes)
        XCTAssertNil(try row(3, in: model).place)
        XCTAssertFalse(try row(3, in: model).titleMatches.isEmpty)
    }

    func testTranscriptPlaceIsReadOnlyForAnAppearedRow() async throws {
        reads.add(1, title: "One", transcript: "the launch")
        reads.add(2, title: "Two", transcript: "the launch")
        let model = await loadedModel()
        await type("launch", in: model)
        XCTAssertEqual(reads.count("transcript:1") + reads.count("transcript:2"), 0)

        await model.rowAppeared(1)
        XCTAssertEqual(matched(try row(1, in: model).place), "launch")
        XCTAssertNil(try row(2, in: model).place)
        XCTAssertEqual(reads.count("transcript:2"), 0)

        model.rowDisappeared(1)
        await model.refresh()
        await model.settle()
        XCTAssertEqual(reads.count("transcript:1"), 1)
    }

    func testNewTextReadsThePlaceOfRowsAlreadyOnScreen() async throws {
        reads.add(1, title: "One", transcript: "the launch and the pricing")
        let model = await loadedModel()
        await type("launch", in: model)
        await model.rowAppeared(1)
        XCTAssertEqual(matched(try row(1, in: model).place), "launch")

        model.text = "pricing"
        XCTAssertNil(try row(1, in: model).place)
        await model.settle()
        XCTAssertEqual(matched(try row(1, in: model).place), "pricing")
    }

    func testRefreshReadsThePlaceAgainAfterTheTranscriptChanged() async throws {
        reads.add(1, title: "One", transcript: "the launch")
        let model = await loadedModel()
        await type("launch", in: model)
        await model.rowAppeared(1)

        reads.setTranscript(1, "a new launch")
        reads.hold("transcript:1")
        let refresh = Task { await model.refresh() }
        await reads.untilHeld("transcript:1")
        XCTAssertEqual(try row(1, in: model).place?.excerpt.text, "the launch")
        reads.release("transcript:1")
        await refresh.value
        await model.settle()
        XCTAssertEqual(try row(1, in: model).place?.excerpt.text, "a new launch")
    }

    func testALatePlaceForOldTextIsDropped() async throws {
        reads.add(1, title: "One", transcript: "the launch and the pricing")
        let model = await loadedModel()
        await type("launch", in: model)
        reads.hold("transcript:1")
        let late = Task { await model.rowAppeared(1) }
        await reads.untilHeld("transcript:1")

        await type("pricing", in: model)
        XCTAssertEqual(matched(try row(1, in: model).place), "pricing")
        reads.release("transcript:1")
        await late.value
        XCTAssertEqual(matched(try row(1, in: model).place), "pricing")
    }

    /// The new text finds the row by its notes, so no newer transcript read
    /// replaces the late one.
    func testALatePlaceDoesNotReplaceAFieldPlace() async throws {
        reads.add(1, title: "One", transcript: "the launch", notes: "the pricing")
        let model = await loadedModel()
        await type("launch", in: model)
        reads.hold("transcript:1")
        let late = Task { await model.rowAppeared(1) }
        await reads.untilHeld("transcript:1")

        await type("pricing", in: model)
        reads.release("transcript:1")
        await late.value
        XCTAssertEqual(try row(1, in: model).place?.source, .notes)
    }

    func testAPlaceReadForARowThatLeftIsDropped() async throws {
        reads.add(1, title: "One", transcript: "the old launch")
        let model = await loadedModel()
        await type("launch", in: model)
        reads.hold("transcript:1")
        let late = Task { await model.rowAppeared(1) }
        await reads.untilHeld("transcript:1")
        model.rowDisappeared(1)

        reads.setTranscript(1, "the new launch")
        await model.rowAppeared(1)
        XCTAssertEqual(try row(1, in: model).place?.excerpt.text, "the new launch")
        reads.release("transcript:1")
        await late.value
        XCTAssertEqual(try row(1, in: model).place?.excerpt.text, "the new launch")
    }

    func testAPlaceReadForARowThatDoesNotComeBackIsDropped() async throws {
        reads.add(1, title: "One", transcript: "the launch")
        let model = await loadedModel()
        await type("launch", in: model)
        reads.hold("transcript:1")
        let late = Task { await model.rowAppeared(1) }
        await reads.untilHeld("transcript:1")
        model.rowDisappeared(1)
        reads.release("transcript:1")
        await late.value
        XCTAssertNil(try row(1, in: model).place)
    }

    // MARK: People

    func testPlainRefreshDoesNotReadPeopleAgain() async {
        reads.add(1, title: "One", people: ["Bob Lee", "Anna Smith"])
        reads.add(2, title: "Two", people: ["Anna Smith"])
        let model = await loadedModel()
        await model.refresh(peopleChanged: true)
        XCTAssertEqual(reads.count("people"), 0) // the filter was never opened

        await model.loadPeople()
        XCTAssertEqual(model.people, .names(["Anna Smith", "Bob Lee"]))
        await model.refresh()
        await model.refresh()
        XCTAssertEqual(reads.count("people"), 1)
    }

    func testANewRecordingOrAnEditReadsPeopleAgain() async {
        reads.add(1, title: "One", people: ["Anna Smith"])
        let model = await loadedModel()
        await model.loadPeople()

        reads.add(2, title: "Two", people: ["Bob Lee"])
        await model.refresh()
        XCTAssertEqual(reads.count("people"), 2)
        XCTAssertEqual(model.people, .names(["Anna Smith", "Bob Lee"]))

        reads.setPeople(2, ["Carol Ray"])
        await model.refresh(peopleChanged: true)
        XCTAssertEqual(reads.count("people"), 3)
        XCTAssertEqual(model.people, .names(["Anna Smith", "Carol Ray"]))
        await model.refresh()
        XCTAssertEqual(reads.count("people"), 3)
    }

    /// The list read of an edit fails: the people of that edit are still owed.
    func testAnEditWhoseRefreshFailedReadsPeopleOnTheNextOne() async {
        reads.add(1, title: "One", people: ["Anna Smith"])
        let model = await loadedModel()
        await model.loadPeople()
        reads.setPeople(1, ["Bob Lee"])
        reads.fail("list")
        await model.refresh(peopleChanged: true)
        reads.recover()
        await model.refresh()
        XCTAssertEqual(model.people, .names(["Bob Lee"]))
    }

    func testPlainRefreshDoesNotRetryAFailedPeopleRead() async {
        reads.add(1, title: "One", people: ["Anna Smith"])
        let model = await loadedModel()
        reads.fail("people")
        await model.loadPeople()
        await model.refresh()
        await model.refresh()
        XCTAssertEqual(model.people, .failed)
        XCTAssertEqual(reads.count("people"), 1)
    }

    /// Also when opening the Filter window took over from the edit's own read.
    func testAPeopleReadOwedToAnEditIsRetried() async {
        reads.add(1, title: "One", people: ["Speaker 2"])
        let model = await loadedModel()
        await model.loadPeople()
        reads.setPeople(1, ["Anna Smith"])
        reads.fail("people")
        reads.hold("people")
        let edit = Task { await model.refresh(peopleChanged: true) }
        await reads.untilHeld("people")
        await model.loadPeople()
        reads.release("people")
        await edit.value
        XCTAssertEqual(model.people, .failed)

        reads.recover()
        await model.refresh()
        XCTAssertEqual(model.people, .names(["Anna Smith"]))
        await model.refresh()
        XCTAssertEqual(reads.count("people"), 4)
    }

    /// Nothing was read, so nothing is out of date: the Filter window reads it all.
    func testAnEditBeforeAnyPeopleReadIsNotOwed() async {
        reads.add(1, title: "One", people: ["Anna Smith"])
        let model = makeModel()
        await model.refresh(peopleChanged: true)
        reads.fail("people")
        await model.loadPeople()
        await model.refresh(quietly: true)
        // The tab comes back: still nothing read that an edit could make old.
        await model.refresh(peopleChanged: true, quietly: true)
        await model.refresh(quietly: true)
        XCTAssertEqual(model.people, .failed)
        XCTAssertEqual(reads.count("people"), 1)
    }

    /// The first read began before the edit, so its answer is already old.
    func testAnEditDuringTheFirstPeopleReadIsNotLost() async {
        reads.add(1, title: "One", people: ["Speaker 2"])
        let model = await loadedModel()
        reads.hold("people")
        let first = Task { await model.loadPeople() }
        await reads.untilHeld("people")
        reads.setPeople(1, ["Anna Smith"])
        await model.refresh(peopleChanged: true)
        reads.release("people")
        await first.value
        XCTAssertEqual(model.people, .names(["Anna Smith"]))
    }

    /// A first read brings everything, so a failed one waits for the Filter
    /// window, also when it answers an edit: the next refreshes leave the error.
    func testAFailedReadForAnEditDuringTheFirstPeopleReadIsNotRepeated() async {
        reads.add(1, title: "One", people: ["Speaker 2"])
        let model = await loadedModel()
        reads.hold("people")
        let first = Task { await model.loadPeople() }
        await reads.untilHeld("people")
        reads.setPeople(1, ["Anna Smith"])
        reads.fail("people")
        await model.refresh(peopleChanged: true)
        reads.release("people")
        await first.value
        XCTAssertEqual(model.people, .failed)
        let count = reads.count("people")

        await model.refresh(quietly: true)
        await model.refresh(quietly: true)
        XCTAssertEqual(model.people, .failed)
        XCTAssertEqual(reads.count("people"), count)

        reads.recover()
        await model.loadPeople()
        XCTAssertEqual(model.people, .names(["Anna Smith"]))
        await model.refresh(quietly: true)
        XCTAssertEqual(reads.count("people"), count + 1)
    }

    func testOpeningFilterAgainShowsARenamedSpeaker() async {
        reads.add(1, title: "One", people: ["Speaker 2"])
        let model = await loadedModel()
        await model.loadPeople()
        reads.setPeople(1, ["Anna Smith"])
        reads.hold("people")
        let again = Task { await model.loadPeople() }
        await reads.untilHeld("people")
        XCTAssertEqual(model.people, .names(["Speaker 2"]))
        reads.release("people")
        await again.value
        XCTAssertEqual(model.people, .names(["Anna Smith"]))

        model.filters.person = "Anna Smith"
        await model.settle()
        XCTAssertEqual(ids(model), [1])
    }

    func testTheNewestPeopleReadWins() async {
        reads.add(1, title: "One", people: ["Speaker 2"])
        let model = await loadedModel()
        reads.hold("people")
        let old = Task { await model.loadPeople() }
        await reads.untilHeld("people")
        XCTAssertEqual(model.people, .loading)
        reads.setPeople(1, ["Anna Smith"])
        await model.loadPeople()
        reads.release("people")
        await old.value
        XCTAssertEqual(model.people, .names(["Anna Smith"]))
    }

    // MARK: Privacy and wiring

    /// MEETPRIV-02: a private recording is found here, but the line for the chat
    /// takes nothing from it.
    func testMeetPriv02AskAILineHoldsOnlyTextAndLabels() async throws {
        reads.add(
            1, title: "Secret merger", transcript: "budget is ninety", eventTitle: "Board call",
            notes: "never share", people: ["Carol Ray"], isPrivate: true)
        let model = await loadedModel()
        await type("budg", in: model)
        await model.rowAppeared(1)
        XCTAssertEqual(try row(1, in: model).place?.excerpt.text, "budget is ninety")

        model.filters.only = [.noMeeting]
        await model.settle()
        XCTAssertEqual(ids(model), [1])
        let locale = Locale(identifier: "en_GB")
        XCTAssertEqual(
            model.filters.askAILine(text: model.text, calendar: calendar, locale: locale),
            "Find in my meeting recordings: budg. Only: no meeting.")

        model.filters.only = [.isPrivate]
        await model.settle()
        XCTAssertEqual(ids(model), [1])
        XCTAssertNil(model.filters.askAILine(text: model.text, calendar: calendar, locale: locale))
    }

    func testTheAppsModelReadsTheDatabase() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let segments = try XCTUnwrap(TranscriptSegments.encode([
            TranscriptUtterance(idx: 0, startSec: 0, endSec: 1, speaker: "Anna Smith", text: "the launch", deleted: false)
        ]))
        try await manager.dbPool.write { db in
            try TestDatabase.insertMeetingTranscript(
                db, id: 1, title: "Weekly", transcriptText: "the launch", notesMD: "banner",
                segmentsJSON: segments)
            try TestDatabase.insertMeetingTranscript(db, id: 2, title: "Other", transcriptText: "nothing")
        }
        let appState = AppState.isolated()
        appState.initCalendarAccounts(dbPool: manager.dbPool)
        let model = try XCTUnwrap(appState.recordingSearch)

        await model.refresh()
        XCTAssertEqual(ids(model), [2, 1])
        await type("banner launch", in: model)
        await model.rowAppeared(1)
        XCTAssertEqual(ids(model), [1])
        XCTAssertEqual(try row(1, in: model).place?.source, .notes)
        await type("launch", in: model)
        XCTAssertEqual(try row(1, in: model).place?.source, .transcript)
        await model.loadPeople()
        XCTAssertEqual(model.people, .names(["Anna Smith"]))
    }
}

private final class SetClock {
    var now = Date(timeIntervalSince1970: 1_778_760_000) // 14 May 2026, 12:00 UTC
}

/// An archive in memory. A read can be held until the test releases it, or made
/// to fail; it answers with the archive as it was when the read began.
private final class FakeRecordingReads: @unchecked Sendable {
    private struct Recording {
        var item: RecordingListItem
        var notes: String?
        var transcript: String
        var speakers: [String]
        /// The guests of its event.
        var people: [String]
    }

    private struct Failure: Error {}

    private let lock = NSLock()
    private let signal = StateSignal()
    private var recordings: [Int64: Recording] = [:]
    private var log: [String] = []
    private var toHold: Set<String> = []
    private var held: [String: CheckedContinuation<Void, Never>] = [:]
    private var failing: Set<String> = []
    /// A read whose task was cancelled ends with an error, as GRDB's do.
    var throwsWhenCancelled = false

    var readers: RecordingSearchReaders {
        RecordingSearchReaders(
            list: { try await self.read("list") { $0.values.map(\.item).sorted { $0.id > $1.id } } },
            fields: {
                try await self.read("fields") {
                    $0.map { RecordingFields(id: $0.key, notes: $0.value.notes, attendees: $0.value.people) }
                }
            },
            transcriptMatches: { word in
                try await self.read("matches:\(word)") { recordings in
                    Set(recordings.filter { !RecordingSearch.matches(in: $0.value.transcript, words: [word]).isEmpty }.keys)
                }
            },
            people: {
                try await self.read("people") {
                    $0.map { RecordingPeople(id: $0.key, speakers: $0.value.speakers, attendees: $0.value.people) }
                }
            },
            transcript: { id in try await self.read("transcript:\(id)") { $0[id]?.transcript } })
    }

    private func read<Value>(_ name: String, _ value: ([Int64: Recording]) -> Value) async throws -> Value {
        let (answer, fails, holds) = lock.withLock {
            log.append(name)
            return (value(recordings), failing.contains(name), toHold.remove(name) != nil)
        }
        if holds {
            await withCheckedContinuation { continuation in
                lock.withLock { held[name] = continuation }
                signal.changed()
            }
        }
        if throwsWhenCancelled { try Task.checkCancellation() }
        if fails { throw Failure() }
        return answer
    }

    // MARK: Holding and failing

    /// Holds the next read of this name; later ones go through.
    func hold(_ name: String) { lock.withLock { _ = toHold.insert(name) } }
    func untilHeld(_ name: String) async {
        await signal.until { self.lock.withLock { self.held[name] != nil } }
    }
    func release(_ name: String) { lock.withLock { held.removeValue(forKey: name) }?.resume() }
    func fail(_ name: String) { lock.withLock { _ = failing.insert(name) } }
    func recover() { lock.withLock { failing = [] } }

    var calls: [String] { lock.withLock { log } }
    func count(_ name: String) -> Int { calls.filter { $0 == name }.count }

    // MARK: The archive

    func add(
        _ id: Int64,
        title: String,
        transcript: String = "",
        eventTitle: String? = nil,
        notes: String? = nil,
        speakers: [String] = [],
        people: [String] = [],
        createdAt: String = "2026-05-14T09:00:00Z",
        isPrivate: Bool = false
    ) {
        let item = RecordingListItem(
            id: id, eventID: nil, eventTitle: eventTitle, title: title, durationSec: 60, langStats: "{}",
            createdAt: createdAt, hasRecap: false, hasNotes: notes != nil, snippet: "", isPrivate: isPrivate)
        let recording = Recording(item: item, notes: notes, transcript: transcript, speakers: speakers, people: people)
        lock.withLock { recordings[id] = recording }
    }

    func remove(_ id: Int64) { lock.withLock { recordings[id] = nil } }
    func setPeople(_ id: Int64, _ people: [String]) { lock.withLock { recordings[id]?.people = people } }
    func setTranscript(_ id: Int64, _ text: String) { lock.withLock { recordings[id]?.transcript = text } }
}
