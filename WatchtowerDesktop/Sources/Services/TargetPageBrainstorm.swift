import Foundation
import WatchtowerCore

/// The Brainstorm button on a target's page (D10), app-wide so a press
/// survives leaving the page: it saves the Intent still being typed, then
/// starts the brainstorm with the current title and Intent. An Intent that
/// could not be saved is kept here beside the reason, for the page to show
/// again when it next appears.
@MainActor
@Observable
final class TargetPageBrainstorm {
    /// Targets whose Intent a press is saving right now.
    private(set) var saving: Set<Int> = []
    /// Why a target's last press started nothing.
    private var errors: [Int: String] = [:]
    /// The Intent as typed when its save failed, and the stored one it was
    /// typed over.
    private var unsaved: [Int: (typed: String, stored: String)] = [:]

    /// The button is there while the target is open: not done, not dismissed.
    static func isOffered(for target: Target) -> Bool {
        !["done", "dismissed"].contains(target.status)
    }

    /// Disabled while this target's brainstorm waits to start or its first
    /// reply is being written, and while a press is saving the Intent.
    func isDisabled(_ targetID: Int, center: TargetBriefCenter) -> Bool {
        saving.contains(targetID) || center.isWorking(targetID)
    }

    func error(for targetID: Int) -> String? {
        errors[targetID]
    }

    /// The words a failed save left unsaved: the page puts them back into
    /// its editor, so the next press does not send the stored Intent. Nil
    /// once the stored Intent is another one: it was changed meanwhile, and
    /// older words must not come back over it.
    func unsavedIntent(for target: Target) -> String? {
        guard let kept = unsaved[target.id], kept.stored == target.intent else { return nil }
        return kept.typed
    }

    /// A later save from the field failed too: the newer words replace the
    /// kept ones. Nothing is kept when no press failed before.
    func intentNotSaved(_ target: Target, typed: String) {
        guard unsaved[target.id] != nil else { return }
        unsaved[target.id] = (typed, target.intent)
    }

    /// The target's Intent was saved, by this button or anything else, or the
    /// owner put the stored one back: the kept words and the reason are no
    /// longer true.
    func intentSaved(_ targetID: Int) {
        unsaved[targetID] = nil
        errors[targetID] = nil
    }

    /// The target was deleted.
    func forget(targetID: Int) {
        intentSaved(targetID)
        saving.remove(targetID)
    }

    /// Saves `typedIntent` when it differs from the stored one (`saveIntent`
    /// answers nil, or why it could not), then starts the brainstorm.
    /// - Returns: true when it started: the page goes to Assistant. False
    ///   when the press was ignored or the Intent could not be saved; then
    ///   nothing is sent, `error(for:)` says why and `unsavedIntent(for:)`
    ///   keeps the words.
    func start(
        target: Target,
        typedIntent: String,
        center: TargetBriefCenter,
        saveIntent: (String) async -> String?
    ) async -> Bool {
        guard !isDisabled(target.id, center: center) else { return false }
        errors[target.id] = nil
        let intent = typedIntent.trimmingCharacters(in: .whitespacesAndNewlines)
        if intent != target.intent {
            saving.insert(target.id)
            let failure = await saveIntent(intent)
            saving.remove(target.id)
            if let failure {
                errors[target.id] = failure
                unsaved[target.id] = (typedIntent, target.intent)
                return false
            }
        }
        intentSaved(target.id)
        center.startBrief(target: target,
                          text: TargetComposerLogic.brainstormText(title: target.text, intent: intent), brainstorm: true)
        return true
    }
}
