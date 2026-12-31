import Foundation

/// The sentences of the Watchman mode on the phone; the Mac's sheet says the same (`WatchmanArmingCopy`).
public enum WatchmanText {
    public static let sentWaits = "Sent — waits for your tower"
    public static let needsGoal = "Hand over needs a goal and a criterion"
    public static let changedElsewhere = "Changed elsewhere — reload"
    public static let drafting = "Drafting…"
    public static let draftFailed = "Couldn't draft — write them yourself"
    public static let goalTakenBack = "Not saved: this session was taken back. Reload to keep a goal on its target without handing it over."
    public static let goalTakenBackNoTarget = "Not saved: this session was taken back. Hand it over again to give it a goal."
    public static let instructionTakenBack = "Not saved: this session was taken back. Hand it over again to give it an instruction."
    public static let handOverTakenBack = "Not handed over: this session was taken back meanwhile. Hand it over again if you mean to."
    public static let tooLateToUndo = "Too late to undo"
    public static let mergingQuestion = "Who merges on this project"
    public static let mergingUnknown = "Can't hand over here: your Mac didn't say who merges on this project. Hand it over there."
    static let notDone = "Your tower could not do this. Try again."

    static func mergingChosen(_ choice: WatchmanAutoMerge) -> String {
        switch choice {
        case .off: "Merging on this project: you merge; Watchman stops at a reviewed, green branch."
        case .umbrella: "Merging on this project: Watchman merges tasks into the umbrella; the umbrella into main stays yours."
        case .all: "Merging on this project: Watchman merges everything, main included."
        }
    }

    public static func mergingChoice(_ choice: WatchmanAutoMerge) -> String {
        switch choice {
        case .off: "I merge — Watchman stops at a reviewed, green branch"
        case .umbrella: "Watchman merges tasks into the umbrella; I merge into main"
        case .all: "Watchman merges everything, main included"
        }
    }

    /// After a Take back, while a target above still hands the session to Watchman: the Mac's words.
    public static func stillHandedOver(target: Int64) -> String {
        "#\(target) is still handed over: take it back on its panel too, or Watchman keeps working on it"
    }

    /// The same, while the session that started this one still hands it to Watchman.
    public static func stillHandedOver(session: Int64) -> String {
        "Session \(session) is still handed over: take it back there too, or Watchman keeps working on it"
    }

    /// The lines of a Take back's `warning` that name the sessions released with it (Go's `watchmangoal.ReleasedLine`);
    /// each starts on a new line, "" when there is none.
    static func releasedLines(of warning: String?) -> String {
        (warning ?? "").split(separator: "\n").filter { $0.hasPrefix("Released with it: ") }.map { "\n" + $0 }.joined()
    }

    // MARK: Who approves (the Mac's `WatchmanSetupCopy` and `WatchmanArmingCopy`)

    public static let reviewsQuestion = "Who approves before work goes on?"
    public static let reviewsCardCaption = "Yours wait in your asks. Watchman answers the rest."
    public static let whoApproves = "Who approves"
    public static let whoApprovesCaption =
        "Yours wait in your asks. A change counts from the next review; one already waiting for you stays yours."
    public static let reviewsBlockTitle = "Who approves on this project"
    public static let reviewsSetElsewhere = "Who approves was set elsewhere. Check it, then hand over again."
    public static let reviewsToChoose = "Choose who approves the design, the spec and the plan, then hand over again."
    public static let reviewsUnreadable =
        "Could not read who approves on this project: your Mac sent it in a form this iPhone can't read. Hand it over there."

    /// The choices made elsewhere for documents a refused hand-over asked about, shown beside the rows still asked.
    public static func reviewsSetMeanwhile(_ choices: [(WatchmanReviewDoc, WatchmanReviewer)]) -> String {
        "Set elsewhere meanwhile: " + choices.map { reviewDoc($0.0) + " — " + reviewer($0.1) }.joined(separator: ", ") + "."
    }

    public static func reviewDoc(_ doc: WatchmanReviewDoc) -> String {
        switch doc {
        case .design: "Design"
        case .spec: "Spec"
        case .plan: "Plan"
        }
    }

    public static func reviewCaption(_ doc: WatchmanReviewDoc) -> String {
        switch doc {
        case .design: "mockups and layouts"
        case .spec: "what gets built"
        case .plan: "how it is split into tasks"
        }
    }

    public static func reviewer(_ reviewer: WatchmanReviewer) -> String {
        switch reviewer {
        case .me: "Me"
        case .watchman: "Watchman"
        }
    }

    /// The one line a hand-over shows once all three are stored; a missing one is the owner's.
    public static func approvalsLine(_ choice: [WatchmanReviewDoc: WatchmanReviewer]) -> String {
        let mine = WatchmanReviewDoc.allCases.filter { choice[$0] != .watchman }
        let his = WatchmanReviewDoc.allCases.filter { choice[$0] == .watchman }
        let head = "Approvals on this project: "
        if his.isEmpty { return head + "design, spec and plan are yours." }
        if mine.isEmpty { return head + "Watchman approves designs, specs and plans." }
        let yours = list(mine.map(\.rawValue)) + (mine.count == 1 ? " is yours" : " are yours")
        return head + yours + "; Watchman approves " + list(his.map { $0.rawValue + "s" }) + "."
    }

    private static func list(_ items: [String]) -> String {
        guard let last = items.last else { return "" }
        return items.count == 1 ? last : items.dropLast().joined(separator: ", ") + " and " + last
    }

    static func tooLong(_ what: String, _ count: Int, _ limit: Int) -> String {
        "\(what) has \(count) characters, at most \(limit) are kept"
    }
}
