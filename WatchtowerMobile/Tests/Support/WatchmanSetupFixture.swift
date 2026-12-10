import Foundation
import WatchtowerKit

/// Setup records for the wiring tests and the shots.
@MainActor
final class WatchmanSetupFixture: WatchmanSetupReading {
    private let payload: Data?

    init(
        value: String = "all",
        source: String = "default",
        goal: String = "",
        armed: Bool = false,
        learning: String = "Not learning on this project yet"
    ) {
        let hint = armed ? "Now: Watchman merges everything, as before. Pick another and Save to change it." : ""
        payload = Data("""
        {"workbench_id":1,"goal":"\(goal)","watchman":{"settings":{"auto_merge":{"value":"\(value)","source":"\(source)"}},
        "armed":\(armed),"pre_fill":"\(armed ? "all" : "umbrella")","pre_fill_hint":"\(hint)",
        "limits":[{"id":1,"kind":"command","pattern":"terraform apply"}],"learning_line":"\(learning)"}}
        """.utf8)
    }

    func observeSetup(workbenchID: Int64, onChange: @escaping @MainActor (Data?) -> Void) -> AnyObject {
        onChange(payload)
        return self
    }

    /// A model over this record whose saves fail with `refusal`.
    func model(refusal: String = "") -> WatchmanSettingsModel {
        let model = WatchmanSettingsModel(workbenchID: 1, link: .init(
            send: { _, _ in throw CancellationError() }, dismiss: { _ in }, withdraw: { _ in }, sendError: { _ in refusal },
            undelivered: { "" }))
        model.read(from: self)
        return model
    }
}
