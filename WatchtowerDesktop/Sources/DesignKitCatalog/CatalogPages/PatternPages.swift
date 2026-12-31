import DesignKit
import SwiftUI

// The Patterns pages (spec §2.3): the kit's components composed the way a
// real screen composes them, on the app's own surfaces.

// MARK: - Settings

struct SettingsPatternPage: View {
    @State private var launchAtLogin = true
    @State private var showInMenuBar = true
    @State private var notifyRuns = true
    @State private var digest = false
    @State private var cadence = "Daily"
    @State private var email = "owner@example.com"
    @State private var workspace = "acme"

    var body: some View {
        Sample("A settings page of a new window: titled sections on soft cards, no dividers, the one primary action trailing",
               usage: "SettingsSection(title: \"Notifications\", caption: …, footer: …, isBusy: …) { SettingRow(title:caption:) { control } }") {
            VStack(alignment: .leading, spacing: Spacing.wide) {
                SettingsSection(title: "General") {
                    SettingRow(title: "Launch at login") {
                        Toggle("Launch at login", isOn: $launchAtLogin).labelsHidden()
                    }
                    SettingRow(title: "Show in the menu bar", caption: "The tray shows sync state and the next meeting") {
                        Toggle("Show in the menu bar", isOn: $showInMenuBar).labelsHidden()
                    }
                }
                SettingsSection(title: "Notifications", footer: "Applies to the acme workspace only.") {
                    SettingRow(title: "Notify when a run finishes") {
                        Toggle("Notify when a run finishes", isOn: $notifyRuns).labelsHidden()
                    }
                    SettingRow(title: "Morning digest", caption: "A summary of the night's activity") {
                        Toggle("Morning digest", isOn: $digest).labelsHidden()
                    }
                    SettingRow(title: "Cadence") {
                        Picker("Cadence", selection: $cadence) {
                            ForEach(["Hourly", "Daily", "Weekly"], id: \.self) { Text($0) }
                        }
                        .labelsHidden()
                        .fixedSize()
                    }
                }
                SettingsSection(title: "iPhone", footer: "A control the organization's policy decides: .managedByOrganization(locked)") {
                    SettingRow(title: "Sync to iPhone", caption: "Boards, sessions and asks on your phone") {
                        Toggle("Sync to iPhone", isOn: .constant(false)).labelsHidden()
                            .managedByOrganization(true)
                    }
                }
                SettingsSection(title: "Timings", caption: "A caption under the title; isBusy: a read in flight.", isBusy: true) {
                    SettingRow(title: "Phone action read → applied") {
                        Text("p50 38 ms").font(.caption.monospacedDigit()).foregroundStyle(.secondary)
                    }
                }
                SettingsSection(title: "Account") {
                    SettingRow(title: "Workspace", caption: "Shown in the window title") {
                        TextField("Workspace", text: $workspace).textFieldStyle(.kit).frame(width: 200)
                    }
                    SettingRow(title: "Email") {
                        TextField("Email", text: $email).textFieldStyle(.kit).frame(width: 200)
                    }
                    SettingRow(title: "Signed in as owner@example.com", caption: "Disconnecting removes the local token") {
                        Button("Disconnect") {}.buttonStyle(.kitDestructive)
                    }
                }
                HStack(spacing: Spacing.regular) {
                    Spacer()
                    Button("Revert") {}.buttonStyle(.kitSecondary)
                    Button("Save") {}.buttonStyle(.kitPrimary)
                }
            }
            .frame(maxWidth: 560)
        }
    }
}

// MARK: - Panels

struct PanelsPage: View {
    private static let sessions = ["acme setup", "Billing export", "Login redirect", "Invoice PDF layout", "Weekly sync notes"]
    private static let targets = ["CSV columns", "Nightly schedule", "Retry failed rows", "Email the report"]

    @AppStorage("gallery.sessionsPanelWidth") private var sessionsWidth = 220.0
    @State private var liveSessionsWidth: Double?
    @State private var session = "Billing export"
    @State private var target: String? = "Nightly schedule"

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.hero) {
            Sample("A tabbed side panel (drag its edge), the content on the detail backdrop, and a detail panel "
                   + "beside it (drag its edge; pick a target to open it, Close to hide it)",
                   usage: "PanelSplit(isPanelShown:width: PanelSplitWidth(key:range:ideal:)) { main } panel: { detail }") {
                HStack(spacing: 0) {
                    sessionsPanel
                        .frame(width: liveSessionsWidth ?? min(max(sessionsWidth, 160), 320))
                        .panelSurface()
                    PanelResizeHandle(width: $sessionsWidth, liveWidth: $liveSessionsWidth, range: 160...320)
                        .detailBackground()
                    PanelSplit(isPanelShown: target != nil,
                               width: PanelSplitWidth(key: "gallery.detailPanelWidth", range: 220...360, ideal: 260)) {
                        board
                    } panel: {
                        detailPanel
                    }
                    .detailBackground()
                }
                .frame(height: 380)
                .gallerySampleFrame()
            }
            Sample("panelListStyle(): a hand-built split's list over the window colour, never the sidebar material",
                   usage: "List { … }.panelListStyle()") {
                List(Self.targets, id: \.self) { Label($0, systemImage: "circle") }
                    .panelListStyle()
                    .frame(width: 280, height: 130)
                    .gallerySampleFrame()
            }
        }
    }

    /// The Workbench sessions panel: a plain list of tab rows, the selected
    /// one running into the content beside it.
    private var sessionsPanel: some View {
        List {
            ForEach(Self.sessions, id: \.self) { title in
                HStack(spacing: Spacing.regular) {
                    Image(systemName: "terminal").foregroundStyle(.secondary)
                    Text(title).lineLimit(1)
                    Spacer(minLength: 0)
                    if title == "Billing export" { CountBadge(text: "#42") }
                }
                .panelTab(isSelected: session == title)
                .onTapGesture { session = title }
            }
        }
        .clearPlainList()
    }

    /// The content: the selected session's targets on the detail backdrop.
    private var board: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            Text(session).font(.headline).padding([.horizontal, .top], Spacing.medium)
            List(Self.targets, id: \.self) { title in
                HStack {
                    Text(title)
                    Spacer()
                    Chip(text: title == Self.targets[1] ? "In progress" : "To do",
                         color: Tone.status(title == Self.targets[1] ? "blue" : "gray"), dot: true)
                }
                .kitRow(isSelected: target == title)
                .onTapGesture { target = title }
                .listRowSeparator(.hidden)
                .listRowInsets(EdgeInsets(top: 1, leading: Spacing.regular, bottom: 1, trailing: Spacing.regular))
            }
            .workspaceListStyle()
        }
    }

    private var detailPanel: some View {
        VStack(alignment: .leading, spacing: Spacing.medium) {
            HStack {
                Text(target ?? "").font(.headline)
                Spacer()
                Button("Close") { target = nil }.buttonStyle(.kitQuiet)
            }
            HStack(spacing: Spacing.regular) {
                MenuLabel(text: "In progress", systemImage: "circle.lefthalf.filled", color: Tone.status("blue"))
                MenuLabel(text: "Medium", systemImage: "flag.fill", color: Tone.priority("medium"))
            }
            SectionHeader(title: "Description", systemImage: "text.alignleft")
            Text("Run the acme billing export every night at 02:00 and keep the last seven files.")
                .font(.callout)
                .foregroundStyle(.secondary)
            SectionHeader(title: "Comments", systemImage: "text.bubble", count: 2)
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        .panelBackground()
    }
}

// MARK: - Popover

struct PopoverPage: View {
    @State private var isOpen = false

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.hero) {
            Sample("A real popover: click the button", usage: ".popover(isPresented: $isOpen) { body.popoverSurface() }") {
                Button("New target…") { isOpen = true }
                    .buttonStyle(.kitSecondary)
                    .popover(isPresented: $isOpen, arrowEdge: .bottom) {
                        NewTargetForm { isOpen = false }
                            .popoverSurface()
                    }
            }
            Sample("The same body drawn in place over the popover material, so it shows without a click") {
                NewTargetForm {}
                    .popoverSurface()
                    .background(PopoverMaterial())
                    .gallerySampleFrame()
            }
        }
    }
}

/// A popover's body: a title, a field, a few picks, and the one action,
/// enabled once the field has text.
private struct NewTargetForm: View {
    let onDone: () -> Void
    @State private var title = ""
    @State private var picked = "Billing export"

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.medium) {
            Text("New target").font(.headline)
            TextField("What needs doing in acme?", text: $title).textFieldStyle(.kit)
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text("Under").font(.caption).foregroundStyle(.secondary)
                ForEach(["Billing export", "Login redirect", "No parent"], id: \.self) { name in
                    Label(name, systemImage: name == "No parent" ? "tray" : "folder")
                        .kitRow(isSelected: picked == name)
                        .onTapGesture { picked = name }
                }
            }
            HStack(spacing: Spacing.regular) {
                Spacer()
                Button("Cancel", action: onDone).buttonStyle(.kitSecondary)
                Button("Create", action: onDone)
                    .buttonStyle(.kitPrimary)
                    .disabled(title.trimmingCharacters(in: .whitespaces).isEmpty)
            }
        }
        .padding(Spacing.large)
        .frame(width: 320)
    }
}

// MARK: - Pane header & strip

/// The chrome on top of a pane as the Workbench session view draws it, and
/// the Inbox's card pane reuses it: the title row with its tabs in one
/// capsule and its icons, the slim strip under it, the dark working area.
struct PaneChromePage: View {
    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.hero) {
            Sample("KitPaneHeader: what leads, the controls after the name, the trailing edge; a narrow pane truncates the name first",
                   usage: "KitPaneHeader { name } center: { KitSegmentedPicker(…); Spacer(); icons } trailing: { … }") {
                PaneChromeSample.header().frame(maxWidth: 640)
            }
            Sample("KitPaneStrip: a dot and crumbs leading, KitStripToggles and buttons trailing; a Divider() goes under it",
                   usage: "KitPaneStrip { crumbs } trailing: { KitStripToggle(\"Report\", isOn: $report, help: …).segmentCapsule() }") {
                PaneChromeSample.strip().frame(maxWidth: 640)
            }
            Sample("KitStripToggle: one view toggle with its own hover; a row shares one capsule, a lone one wraps its own",
                   usage: "KitStripToggle(\"Board\", systemImage: \"rectangle.split.3x1\", isOn: $board, help: \"Show the board\")") {
                PaneTogglesSample()
            }
            Sample("kitStrip: a button or a menu beside lone toggles, at a StripButton width: neutral, disabled, tinted at double "
                   + "width, then the icon widths of a split pane",
                   usage: "Button(\"Hand over\") { … }.buttonStyle(.kitStrip(width: StripButton.width))") {
                StripButtonsSample()
            }
        }
    }
}

/// The page's header and strip, also drawn alone by the design shots
/// (`kit-pane-header`, `kit-pane-strip`).
@MainActor
enum PaneChromeSample {
    static func header() -> some View { PaneHeaderSample() }
    static func strip() -> some View { PaneStripSample() }
}

/// `▤ acme billing export   Session | Board | Files   ⧉ ⋯`.
private struct PaneHeaderSample: View {
    @State private var tab = "Session"
    @State private var split = false

    var body: some View {
        KitPaneHeader {
            Button {} label: { Image(systemName: "sidebar.leading") }
                .buttonStyle(.kitQuiet)
            Text("acme billing export").font(.headline).lineLimit(1)
        } center: {
            // One exclusive choice: the kit's picker, not a row of toggles.
            KitSegmentedPicker(title: "View", selection: $tab, segments: Self.tabs.map {
                KitSegment(value: $0.title, title: $0.title, systemImage: $0.image, help: "Show \($0.title)")
            })
            .layoutPriority(1)
            Spacer(minLength: Spacing.regular)
            Button { split.toggle() } label: { Image(systemName: "rectangle.split.2x1") }
                .buttonStyle(.kitIcon(isOn: split))
            Button {} label: { Image(systemName: "ellipsis") }
                .buttonStyle(.kitIcon(isOn: false))
        } trailing: {
            EmptyView()
        }
    }

    private static let tabs = [("Session", "terminal"), ("Board", "rectangle.split.3x1"), ("Files", "folder")]
        .map { (title: $0.0, image: $0.1) }
}

/// `● acme setup ▾  main   …   Workchat  Report`.
private struct PaneStripSample: View {
    @State private var report = true

    var body: some View {
        KitPaneStrip {
            HStack(spacing: Spacing.small) {
                Image(systemName: "circle.fill").font(.system(size: IconSize.stateDot)).foregroundStyle(Tone.status("green"))
                Text("acme setup")
                Image(systemName: "chevron.down").imageScale(.small)
            }
            .foregroundStyle(.secondary)
            Label("main", systemImage: "arrow.triangle.branch").foregroundStyle(.secondary)
        } trailing: {
            KitStripToggle("Workchat", isOn: .constant(false), help: "Show the Workchat").segmentCapsule().fixedSize()
            KitStripToggle("Report", isOn: $report, help: "Show the report").segmentCapsule()
        }
    }
}

/// A row in one capsule, and lone toggles with and without an icon.
private struct PaneTogglesSample: View {
    @State private var views: Set<String> = ["Board"]

    var body: some View {
        HStack(spacing: Spacing.large) {
            HStack(spacing: Spacing.tight) {
                toggle("Board", image: "rectangle.split.3x1")
                toggle("Files", image: "folder")
            }
            .segmentCapsule()
            toggle("Report", image: nil).segmentCapsule()
        }
        .fixedSize()
    }

    private func toggle(_ title: String, image: String?) -> some View {
        KitStripToggle(title, systemImage: image, isOn: Binding(
            get: { views.contains(title) },
            set: { if $0 { views.insert(title) } else { views.remove(title) } }
        ), help: "Show \(title)")
    }
}

/// The strip's buttons at each `StripButton` width, beside a toggle of the same one.
private struct StripButtonsSample: View {
    @State private var report = true

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.medium) {
            HStack(spacing: Spacing.regular) {
                KitStripToggle("Report", isOn: $report, help: "Show the report", width: StripButton.width).segmentCapsule()
                Button("Hand over") {}.buttonStyle(.kitStrip(width: StripButton.width))
                Button("Hand over") {}.buttonStyle(.kitStrip(width: StripButton.width)).disabled(true)
                Button("Tinted") {}.buttonStyle(.kitStrip(width: StripButton.width, tint: Tone.status("purple")))
            }
            HStack(spacing: Spacing.regular) {
                Menu("Held · 7/10 tasks · 6 h") { Button("Take back") {} }
                    .menuStyle(.button)
                    .menuIndicator(.hidden)
                    .buttonStyle(.kitStrip(width: StripButton.doubleWidth, tint: Tone.status("purple")))
                Button {} label: { Image(systemName: "eye") }
                    .buttonStyle(.kitStrip(width: StripButton.iconWidth))
                Button {} label: { Image(systemName: "eye") }
                    .buttonStyle(.kitStrip(width: StripButton.iconDoubleWidth, tint: Tone.status("purple")))
            }
        }
        .fixedSize()
    }
}
