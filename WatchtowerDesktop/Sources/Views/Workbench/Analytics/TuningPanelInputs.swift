import WatchtowerCore

/// The figures line the tuning session's brief carries, from the pane's
/// report and the coach's status; nil while the report for the pane's
/// period and agent has not answered.
enum TuningPanelInputs {
    static func figures(
        overview: AgentReportOverview?,
        status: CoachStatus?,
        query: AgentAnalyticsCenter.Query
    ) -> TuningChatTexts.Figures? {
        guard let overview, AgentAnalyticsFormat.period(of: overview) == query.period,
              AgentAnalyticsFormat.agent(of: overview) == query.agent else {
            return nil
        }
        let cost = status?.metrics.taskCostUSD
        let perTask = cost?.known == true ? cost?.value : nil
        return TuningChatTexts.Figures(
            days: query.period.rawValue, sessions: overview.totals.sessions,
            tasks: overview.tasks.count + (overview.tasksMore ?? 0), costUSD: overview.totals.costUSD,
            perTaskUSD: perTask, previousPerTaskUSD: perTask == nil ? nil : cost?.previous
        )
    }
}
