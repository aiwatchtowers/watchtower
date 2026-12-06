import Foundation

/// The owner's words for a coach signal: the twin of Go's
/// `agentreport.SignalLabel` (shared golden
/// `internal/agentreport/testdata/signal_labels.json`, tested in
/// `CoachPresentationTests`). The Desktop computes it rather than reading the
/// CLI's `signal_label`, so Home (the table) and the Analytics pane (the CLI)
/// show the same text.
package enum CoachSignalLabel {
    private static let labels: [String: String] = [
        "repeat_runs": "repeat build/test runs per session",
        "fail_streaks": "runs in failure streaks per session",
        "serial_subagents": "back-to-back subagents per session",
        "owner_wait": "owner-wait share of active time",
        "compactions": "compactions per session",
        "repeat_reads": "repeat file reads per session",
        "denied": "denied calls per session",
        "interrupts": "interrupts per session",
        "spec_findings": "findings per first-round spec review",
        "none": "not counted"
    ]

    /// An unknown id reads as itself, as in Go.
    package static func label(_ id: String, arg: String) -> String {
        if id == "denied", !arg.isEmpty { return "denied \(arg) calls per session" }
        return labels[id] ?? id
    }
}
