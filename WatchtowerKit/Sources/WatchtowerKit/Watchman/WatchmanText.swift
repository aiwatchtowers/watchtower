import Foundation

/// The sentences of the Watchman mode on the phone; the Mac's sheet says the same (`WatchmanArmingCopy`).
public enum WatchmanText {
    public static let sentWaits = "Sent — waits for your Mac"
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

    static func tooLong(_ what: String, _ count: Int, _ limit: Int) -> String {
        "\(what) has \(count) characters, at most \(limit) are kept"
    }
}
