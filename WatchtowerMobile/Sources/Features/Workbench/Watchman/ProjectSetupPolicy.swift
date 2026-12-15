import WatchtowerSync

/// Whether the organization's `workbench_only` keeps Project setup read-only: the heartbeat offers no chat, for policy.
enum ProjectSetupPolicy {
    static func policyOff(_ heartbeat: HeartbeatPayload?) -> Bool {
        heartbeat?.chatOffered != true && heartbeat?.capabilities?.chatOffReason == .policy
    }
}
