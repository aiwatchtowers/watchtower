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
        learning: String = "Not learning on this project yet",
        reviews: [String?]? = nil
    ) {
        let hint = armed ? "Now: Watchman merges everything, as before. Pick another and Save to change it." : ""
        let reviewSettings = Self.reviewSettings(reviews)
        payload = Data("""
        {"workbench_id":1,"goal":"\(goal)","watchman":{"settings":{"auto_merge":{"value":"\(value)","source":"\(source)"}\(reviewSettings),
        "checkin_every":{"value":"30m","source":"default"},"parallel_sessions":{"value":"3","source":"default"}},
        "armed":\(armed),"pre_fill":"\(armed ? "all" : "umbrella")","pre_fill_hint":"\(hint)",\(Self.reviewPreFill(reviews))
        "limits":[{"id":1,"kind":"command","pattern":"terraform apply"}],"learning_line":"\(learning)"}}
        """.utf8)
    }

    /// Who approves, as the tower writes it: a nil one is unset (the default `watchman` in force). Nil: an older
    /// tower that sends none.
    private static func reviewSettings(_ reviews: [String?]?) -> String {
        guard let reviews else { return "" }
        let entries = zip(["design", "spec", "plan"], reviews).map { doc, value in
            #","review_\#(doc)":{"value":"\#(value ?? "watchman")","source":"\#(value == nil ? "default" : "project")"}"#
        }
        return entries.joined()
    }

    private static func reviewPreFill(_ reviews: [String?]?) -> String {
        guard reviews != nil else { return "" }
        return #""review_pre_fill":{"design":"me","spec":"me","plan":"watchman","hint":"As on your other projects"},"#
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
