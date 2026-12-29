import Charts
import DesignKit
import SwiftUI
import WatchtowerCore
import WatchtowerInterface

/// Usage → This Mac: how loaded the Mac is, now and over time.
struct MacLoadView: View {
    @Bindable var model: MacLoadModel

    var body: some View {
        MacLoadContent(live: model.live, charts: model.charts, historyFailed: model.historyFailed,
                       installedMemory: model.installedMemory, period: $model.period)
            .macLoadViewer(.tab, of: model)
    }
}

/// The tab as drawn.
struct MacLoadContent: View {
    let live: MacLoadLive
    let charts: MacLoadCharts
    var historyFailed = false
    var installedMemory: Int64?
    @Binding var period: MacLoadPeriod

    var body: some View {
        let load = live.trayState
        ScrollView {
            VStack(alignment: .leading, spacing: Spacing.large) {
                HStack(alignment: .top, spacing: Spacing.medium) {
                    tile("CPU", MacLoadPresentation.cpu(load))
                    tile("Memory", MacLoadPresentation.memory(load))
                    tile("Disk", MacLoadPresentation.disk(load))
                }
                .fixedSize(horizontal: false, vertical: true)
                if let note = live.note(charts: charts) {
                    Text(note).font(.callout).foregroundStyle(.secondary)
                }
                if showsPeriods {
                    KitSegmentedPicker(title: "Period", selection: $period,
                                       segments: MacLoadPeriod.allCases.map { KitSegment(value: $0, title: $0.title) })
                    if historyFailed {
                        Text(MacLoadPresentation.historyFailed).font(.callout).foregroundStyle(.secondary)
                    }
                    if let drawnCharts {
                        MacLoadChartList(data: drawnCharts, installedMemory: installedMemory,
                                         diskUsed: MacLoadPresentation.diskUsedPercent(load))
                            .equatable()
                    }
                }
            }
            .padding(Spacing.wide)
        }
    }

    /// The picker is there whenever another period may have charts. Before
    /// the first answer it is there only with charts kept from the last time.
    var showsPeriods: Bool {
        switch live {
        case .waiting: if case .data = charts { true } else { false }
        case .answered(let state): state.enabled && charts != .empty
        case .noAnswer: false
        }
    }

    /// The charts of the picked period, never another one's.
    var drawnCharts: MacLoadChartData? {
        if case .data(let data) = charts, data.period == period { data } else { nil }
    }

    private func tile(_ title: String, _ value: String) -> some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            Text(title).font(.caption).foregroundStyle(.secondary)
            Text(value).font(.title3.weight(.semibold)).monospacedDigit()
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        .card()
        .accessibilityElement(children: .combine)
    }
}

/// The four charts on one time axis. Equatable, so the numbers above can
/// change every 2 s without the charts being drawn again.
struct MacLoadChartList: View, Equatable {
    let data: MacLoadChartData
    let installedMemory: Int64?
    let diskUsed: String?

    private static let chartHeight: CGFloat = 84
    private static let scaleWidth: CGFloat = 44

    private struct Line {
        let name: String
        let points: [MacLoadChartPoint]
        let color: Color
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.large) {
            chart("CPU", note: data.cpuAverage.map { "average " + MacLoadPresentation.percent($0) },
                  lines: [Line(name: "CPU", points: data.cpu, color: Tone.status("blue"))], top: 100, unit: "%")
            chart("Memory", lines: [Line(name: "used", points: data.memory, color: Tone.status("purple")),
                                    Line(name: "swap", points: data.swap, color: Tone.warning)],
                  top: data.memoryTop(installed: installedMemory), unit: " GB", spoken: data.spokenMemory)
            chart("Disk space", note: diskUsed.map { "used, " + $0 } ?? "used",
                  lines: [Line(name: "used", points: data.diskUsed, color: Tone.status("green"))], top: 100, unit: "%",
                  spoken: MacLoadPresentation.spokenDisk(diskUsed))
            chart("Disk speed", lines: [Line(name: "read", points: data.read, color: Tone.status("blue")),
                                        Line(name: "write, MB/s", points: data.written, color: Tone.status("green"))],
                  top: data.speedTop, unit: "", spoken: data.spokenSpeed, showsTimes: true)
        }
    }

    /// One chart under its title. Two lines are named beside it; one has its
    /// `note` there. VoiceOver reads `spoken`, else the note.
    private func chart(
        _ title: String, note: String? = nil, lines: [Line], top: Double, unit: String, spoken: String? = nil, showsTimes: Bool = false
    ) -> some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            HStack(spacing: Spacing.medium) {
                Text(title).font(.callout.weight(.semibold)).accessibilityAddTraits(.isHeader)
                if lines.count == 1 {
                    if let note { Text(note).font(.caption).foregroundStyle(.secondary) }
                } else {
                    ForEach(lines, id: \.name) { line in
                        HStack(spacing: Spacing.small) {
                            Circle().fill(line.color).frame(width: IconSize.stateDot, height: IconSize.stateDot)
                            Text(line.name).font(.caption).foregroundStyle(.secondary)
                        }
                    }
                }
            }
            plot(lines, top: top, unit: unit, showsTimes: showsTimes)
                .accessibilityElement(children: .ignore)
                .accessibilityLabel("\(title) over the last \(data.period.rawValue)")
                .accessibilityValue(spoken ?? note ?? "no data")
        }
    }

    private func plot(_ lines: [Line], top: Double, unit: String, showsTimes: Bool) -> some View {
        Chart {
            ForEach(lines, id: \.name) { line in
                ForEach(line.points, id: \.at) { point in
                    LineMark(x: .value("Time", point.at), y: .value(line.name, point.value),
                             series: .value("Line", "\(line.name) \(point.segment)"))
                        .foregroundStyle(line.color)
                        .lineStyle(StrokeStyle(lineWidth: Stroke.selection, lineJoin: .round))
                }
                // A line needs two points: one alone is a dot.
                ForEach(Self.alone(line.points), id: \.at) { point in
                    PointMark(x: .value("Time", point.at), y: .value(line.name, point.value))
                        .foregroundStyle(line.color)
                        .symbolSize(12)
                }
            }
        }
        .chartXScale(domain: data.start...data.end)
        .chartYScale(domain: 0...top)
        .chartYAxis {
            AxisMarks(position: .trailing, values: [0, top / 2, top]) { value in
                AxisGridLine()
                AxisValueLabel {
                    // One width, so that the four time axes line up.
                    Text(MacLoadChartData.number(value.as(Double.self) ?? 0) + unit)
                        .frame(width: Self.scaleWidth, alignment: .leading)
                }
            }
        }
        .chartXAxis {
            if showsTimes {
                let ticks = data.ticks()
                AxisMarks(values: ticks.map(\.date)) { value in
                    AxisValueLabel(anchor: value.index == 0 ? .topLeading : value.index == ticks.count - 1 ? .topTrailing : .top) {
                        Text(ticks[value.index].label)
                    }
                }
            }
        }
        // The times are below the plot, not part of its height.
        .chartPlotStyle { $0.frame(height: Self.chartHeight) }
    }

    private static func alone(_ points: [MacLoadChartPoint]) -> [MacLoadChartPoint] {
        Dictionary(grouping: points, by: \.segment).values.filter { $0.count == 1 }.flatMap { $0 }
    }
}

/// The tray popup's line under the plan cards. A click opens the tab.
/// Without an answer from the daemon there is no line.
struct MacLoadTrayLine: View {
    let model: MacLoadModel
    let open: () -> Void

    var body: some View {
        if let load = model.live.trayState {
            Button(action: open) {
                HStack(spacing: Spacing.regular) {
                    Text(MacLoadPresentation.trayCPU(load))
                    Spacer(minLength: 0)
                    Text(MacLoadPresentation.trayMemory(load))
                    Spacer(minLength: 0)
                    Text(MacLoadPresentation.diskFree(load))
                }
                .font(.caption)
                .monospacedDigit()
                .lineLimit(1)
                .padding(Spacing.medium)
                .card()
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .help("Open \(MacLoadPresentation.tabTitle) in Usage")
        }
    }
}

extension View {
    /// Counts this view as a viewer of the load while its window is on
    /// screen. A closed tray popup or a covered window is not one: SwiftUI
    /// does not always answer those with `onDisappear`.
    func macLoadViewer(_ viewer: MacLoadModel.Viewer, of model: MacLoadModel?) -> some View {
        modifier(MacLoadViewing(viewer: viewer, model: model))
    }
}

private struct MacLoadViewing: ViewModifier {
    let viewer: MacLoadModel.Viewer
    /// Nil while the switch is off.
    let model: MacLoadModel?
    @State private var presence = WindowPresence.gone
    /// The model this view is counted by now.
    @State private var counted: MacLoadModel?

    func body(content: Content) -> some View {
        content
            .background(WindowVisibilityReader(presence: $presence))
            .onAppear { count(presence == .onScreen) }
            .onChange(of: presence) { count(presence == .onScreen) }
            .onChange(of: model == nil) { count(presence == .onScreen) }
            .onDisappear { count(false) }
    }

    private func count(_ looking: Bool) {
        let next = looking ? model : nil
        guard next !== counted else { return }
        counted?.disappear(viewer)
        next?.appear(viewer)
        counted = next
    }
}
