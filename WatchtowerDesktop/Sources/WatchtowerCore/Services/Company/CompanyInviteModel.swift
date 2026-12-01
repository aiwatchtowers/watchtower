import Foundation
import Observation

/// The **Invite** page of a stored company (company connections fixes spec
/// §1, #2184): what an admin sends colleagues — Go's invitation text, the
/// connect link and code — read by `company share --slug S --json`, and
/// the IT profile made by `company profile --slug S` (as Publish does).
/// On `AppState`, so the page in the Connections detail area survives a
/// redraw; each open reads again.
///
/// Writers: none. Both verbs only read the stored bundle; nothing here
/// writes a file, a row or a lock.
///
/// Failures: no such slug, a damaged file, the CLI missing or an
/// unreadable answer is `.failed` with the CLI's line, and **Try again**
/// (`retry`) reads again. A model no card opened (no slug) is `.failed`
/// with `noCompanyLine`, never an endless loading line. Two reads racing (re-opened on another card):
/// the last one started wins.
@MainActor
@Observable
package final class CompanyInviteModel {
    package enum State: Equatable, Sendable {
        case loading
        case ready(CompanyShare)
        case failed(String)
    }

    /// No card opened it yet: it says so instead of spinning.
    package private(set) var state: State = .failed(CompanyInviteModel.noCompanyLine)
    /// The company the page was opened for ("" until a card opens it).
    package private(set) var slug = ""

    @ObservationIgnored private let makeStreamer: @MainActor () -> (any CLILineStreaming)?
    @ObservationIgnored private var generation = 0

    package init(makeStreamer: @escaping @MainActor () -> (any CLILineStreaming)?) {
        self.makeStreamer = makeStreamer
    }

    /// A model held in `state`, for the design shots: it runs no CLI.
    package static func preview(_ state: State, slug: String = "acme") -> CompanyInviteModel {
        let model = CompanyInviteModel { nil }
        model.slug = slug
        model.state = state
        return model
    }

    // MARK: Reading

    /// Opening on `slug`: its loading line at once (never the previous
    /// company's page while the read is queued); runs nothing.
    package func prepare(slug: String) {
        self.slug = slug
        state = slug.isEmpty ? .failed(Self.noCompanyLine) : .loading
    }

    /// Reads `slug`'s invitation; a newer call's answer wins. No slug: the
    /// no-company line, and nothing runs.
    package func load(slug: String) async {
        generation += 1
        let mine = generation
        prepare(slug: slug)
        guard !slug.isEmpty else { return }
        let answer = await read(["company", "share", "--slug", slug, "--json"])
        guard mine == generation else { return }
        switch answer {
        case .failure(let line): state = .failed(line.message)
        case .success(let lines):
            guard let last = lines.last(where: { $0.hasPrefix("{") }),
                  let share = try? JSONDecoder().decode(CompanyShare.self, from: Data(last.utf8))
            else {
                state = .failed(Self.noAnswer)
                return
            }
            state = .ready(share)
        }
    }

    /// **Try again** after a failed read.
    package func retry() async {
        await load(slug: slug)
    }

    /// The `.mobileconfig` for IT (`company profile --slug`); nil before a
    /// read landed or when it could not be made.
    package func profile() async -> Data? {
        guard case .ready(let share) = state else { return nil }
        guard case .success(let lines) = await read(["company", "profile", "--slug", share.slug]), !lines.isEmpty
        else { return nil }
        return Data(lines.map { $0 + "\n" }.joined().utf8)
    }

    // MARK: Words

    /// The company's name once read.
    private var company: String? {
        if case .ready(let share) = state { return share.company }
        return nil
    }

    package var title: String {
        company.map { "Invite colleagues to \($0)" } ?? "Invite colleagues"
    }

    package var caption: String {
        let apps = company.map { "\($0)'s apps" } ?? "your company's apps"
        return "Send this to colleagues in Slack or by mail. Anyone with it connects \(apps); it holds no one's sign-in."
    }

    /// Under the values when `company share` could not look the Slack app up
    /// (`slack_app_link_ok` false): why the invitation has no About link — a
    /// failed read, not an app this Mac does not know. Nil otherwise.
    package var slackLinkNote: String? {
        guard case .ready(let share) = state, !share.slackAppLinkOK else { return nil }
        let why = share.slackAppLinkError.isEmpty ? "" : ": \(share.slackAppLinkError)"
        return "The invitation has no link to the Slack app's About page — Watchtower could not read its Slack app\(why). "
            + "The connect link and code work without it."
    }

    package var profileFileName: String {
        CompanySetupWizardModel.profileFileName(company ?? slug)
    }

    package static let loadingLine = "Reading the company's invitation…"
    package static let invitationLabel = "Invitation"
    package static let copyInvitation = "Copy invitation"
    package static let noAnswer = "watchtower gave no readable answer"
    package static let noCompanyLine = "No company is chosen. Open Invite colleagues from a company's card."

    // MARK: The CLI

    private struct Failure: Error {
        let message: String
    }

    /// Every stdout line of one run, or why it failed (the CLI's stderr line).
    private func read(_ args: [String]) async -> Result<[String], Failure> {
        guard let streamer = makeStreamer() else {
            return .failure(Failure(message: CLIRunnerError.binaryNotFound.localizedDescription))
        }
        var lines: [String] = []
        do {
            for try await line in streamer.lines(args: args, stdin: nil) {
                lines.append(line.trimmingCharacters(in: .whitespaces))
            }
        } catch let CLIRunnerError.nonZeroExit(_, stderr) {
            let text = stderr.trimmingCharacters(in: .whitespacesAndNewlines)
            return .failure(Failure(message: text.isEmpty ? Self.noAnswer : text))
        } catch {
            return .failure(Failure(message: error.localizedDescription))
        }
        return .success(lines)
    }
}
