# Plan: Watchtower never opens links from synced content

**Spec:** `docs/superpowers/specs/2026-12-10-no-link-fetch-design.md` (approved in ask #1168; wizard amendment approved in ask #1176)
**Board:** #1251 under group #1250. **Branch:** `feature/no-link-fetch` (from main; one PR into main).

Desktop changes are limited to the company setup wizard (Task 6). The Swift bundle parser (`CompanyBundle.swift`) and the purpose label (`LLMPurposeNames.swift`) stay as they are. No Kit or phone changes.

Inner loop per task: `go test` of the touched packages only, `make lint-diff`. The full gate runs once before the PR.

---

## Task 1 — Storage: refuse, sweep and delete link media

**Depends on:** none

**Files:** new `internal/db/migrations/00222_drop_link_media.sql` (the next free number at implementation time), `internal/db/media.go`, `internal/db/media_test.go`, migration test next to the existing 00156 tests.

**Interfaces:**
- Migration Up: `DELETE FROM media_items WHERE kind = 'link' OR locator LIKE 'url:%';` (the 00156 delete triggers mark `kb_dirty`). Down: no-op comment (deleted rows are not restored).
- `db.RecordMedia` (and every other writer of `media_items` in `internal/db`) refuses a `kind = 'link'` item and an image whose locator starts with `url:`: the item is skipped, nothing is written, and no error is returned for the rest of the batch.
- New `func (db *DB) SweepLinkMedia(ctx) (int64, error)`: the migration's `DELETE`, one autocommit statement; returns the rows removed.
- `ListPendingMedia` never returns such a row (a `WHERE` guard, even if one is present).

**Tests:**
- Migration on a file with pending, `ok` and `failed` link rows, `url:` image rows, Slack-file and Confluence-attachment image rows: only the first group is gone; the parents of the deleted `ok` rows are in `kb_dirty`.
- `RecordMedia` with a mixed batch: link and `url:` image skipped, the file image written.
- `SweepLinkMedia` on directly inserted rows returns the count and leaves file images.
- `go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema'` passes unchanged (no schema change).

---

## Task 2 — Discovery: Slack and Confluence record no links

**Depends on:** Task 1

**Files:** `internal/sync/media.go`, `internal/confluence/storage.go`, `internal/media/confluence.go`, `internal/sync/orchestrator.go` (deny-host wiring), `cmd/root.go` (`linkDenySource` passed into the REPL deps), `cmd/sync.go`, `cmd/slack_backfill.go`, `internal/repl/repl.go`, `internal/repl/commands.go`, their tests.

**Interfaces:**
- Slack discovery records image files only; `<url|label>` tokens are ignored. The per-sync plan (refused hosts) is gone; `Orchestrator.SetDenyHosts` and its callers (`cmd/root.go`, `cmd/sync.go`, `cmd/slack_backfill.go`, `internal/repl`) are removed (`cmd/root.go` stops building `DenyHosts` for the REPL deps; `repl.Deps.DenyHosts` goes).
- The Confluence converter stops listing `a href` and external `ac:image ri:url`; `att:` images and attachment items stay. `extsync.MediaRef.Kind` keeps only `"image"`.

**Tests:**
- A Slack message with several links and one image file records one image row.
- A Confluence page with links, an external `ri:url` image and an attachment image records only the attachment image (and its inline `att:` row).
- A re-upsert of a message that used to have link rows (inserted directly) leaves no link rows.
- Build check for everything this task edits: `go build ./... && go vet ./cmd ./internal/repl`, then `go test ./internal/sync ./internal/confluence ./internal/media ./internal/repl` and `go test ./cmd -run 'Sync|Backfill|Root'`.

---

## Task 3 — Pipeline: delete the fetch and summary path

**Depends on:** Task 1, Task 2

**Files:** delete `internal/media/webfetch/`; `internal/media/pipeline.go`, `describe.go`, `errclass.go`, `policy.go`, `internal/media/linkrule/linkrule.go`; `internal/prompts/defaults.go`, `store.go`; `internal/digest/models.go`; `internal/chat/connectorpolicy/builtin.go` (inline `IsWebScheme` as a local `http`/`https` check); `cmd/confluence.go`, `cmd/company_publish.go`; `internal/daemon/media.go` (`phaseMediaDescribe`) and the media wiring; their tests.

**Interfaces:**
- `phaseMediaDescribe` sweeps (`SweepLinkMedia`, exposed as `Pipeline.Sweep`) right after the `knowledge.enabled` gate and **before** `HasPending`, so an idle cycle sweeps too. A non-zero count is logged. A sweep error is logged and the cycle writes a `media-describe` `pipeline_runs` row carrying it even when `HasPending` is false (a failed sweep is not an idle cycle); when there is pending work the same run row carries the error and the describe work goes on. The rows stay inert either way: `ListPendingMedia` never returns them and nothing renders a link section. No link opener, no `summarize_link` call, no URL fetch anywhere in `internal/media`.
- `linkrule` keeps `NormalizeHostSet` and whatever non-media code still imports; `Fetchable`, `SyncedHosts`, the secret/capability tables and their tests go. `media.DenyHosts`, `DenySource`, `RefusedHosts`, `OrgDomains` go.
- `media.summarize_link` leaves the prompt defaults and the digest purpose list; an existing `prompts` row with that id is ignored.
- `cmd/company_publish.go` stops copying `company.Draft.DenyHosts` into the bundle's `LinkDenyHosts`; `company.Draft.DenyHosts` and `companybundle` parsing are unchanged (saved drafts and old bundles keep loading).
- `config.LinkFetchDenyHosts` stays (parsed, unused), with a comment saying so.

**Tests:**
- Daemon media phase with **no pending image** and a link row plus a `url:` image row inserted directly: both deleted, no opener called, no `pipeline_runs` row (a clean idle cycle).
- Daemon media phase with pending file images and stray link rows: link rows deleted, file images described, the link row never handed to an opener.
- Daemon media phase on an idle cycle with a sweep that fails (a seam returning an error): one `media-describe` `pipeline_runs` row carrying the error; with pending work, the run row carries it and the images are still described.
- New KB-04 guard `TestKB04_NoMediaPackageOpensArbitraryURLs`: a `go/parser` AST scan of every non-test `.go` file under `internal/media` that fails on any selector `http.Client`, `http.Transport`, `http.DefaultClient`, `http.DefaultTransport`, `http.Get`, `http.Head`, `http.Post`, `http.PostForm`, `http.NewRequest`, `http.NewRequestWithContext`, and on any `net` selector that dials or resolves (`net.Dial`, `DialTCP`, `DialUDP`, `DialIP`, `DialUnix`, `DialTimeout`, `net.Dialer`, `net.Lookup*`, `net.Resolver`, `net.DefaultResolver`). Importing `net/http` and `net` is allowed: `image.go` calls `http.DetectContentType` on bytes it already holds, and `net.ParseIP` (in `linkrule.go` and `policy.go` today) only parses. The scan must pass on the tree as Task 3 leaves it, whatever of `isIPLiteral`/`orgDomain` survives; the implementer runs it before deleting `webfetch` too, where it must fail only on `webfetch`'s files (proving the selectors are caught). It also asserts `internal/media/webfetch` does not exist. Mutation check after commit: adding `http.Get("x")` to a file under `internal/media` makes it fail.
- Company publish test: the existing assertion in `cmd/company_publish_test.go` that the draft's hosts reach `b.LinkDenyHosts` is turned round — a draft with `deny_hosts` publishes a bundle with no `link_deny_hosts`; an old bundle carrying it still parses (Go side). Tests that only load or round-trip the field (`cmd/company_test.go`, `cmd/company_publish_rename_test.go`, `internal/company/draft_test.go`, `changes_test.go`) stay.
- `go test ./internal/media/... ./internal/sync ./internal/confluence ./internal/companybundle ./internal/chat/connectorpolicy ./internal/prompts ./internal/digest ./internal/daemon`, and `go test ./cmd -run 'Company|Confluence'` (covers the publish tests; run `go test ./cmd -list 'Company'` first to confirm the publish tests match).

---

## Task 4 — Readers: drop the link-summary half

**Depends on:** none

**Files:** `internal/kb/media.go` (`MediaReaderLine`, the link section renderer, `MediaLinkLabel`), `internal/chat/blocks/blocks.go` (the literal copy), `internal/chat/media_prompt_test.go` (references `MediaLinkLabel`), the `search_knowledge` tool description, the workbench skill (`.agents/skills/watchtower-workbench/SKILL.md` and the embedded pack in `internal/devpack`, with a new pack version and its `testdata` golden).

**Interfaces:**
- `kb.MediaReaderLine` names only `Image (AI description of an attached image)` sections. The link label constant and renderer go; a stray link row (none should exist) renders nothing.
- `TestPromptBlocks_MediaSectionsAreData` keeps tying the two copies together.

**Tests:** first `grep -rn MediaLinkLabel` over the module and fix every hit; then `go build ./... && go test ./internal/kb ./internal/chat ./internal/chat/blocks ./internal/tools ./internal/devpack`.

---

## Task 5 — Docs and inventory

**Depends on:** Task 1, Task 2, Task 3, Task 4, Task 6

**Files:** `docs/features/media-knowledge.md` and its line in `docs/features/README.md`; `docs/guide/features/search-and-knowledge.md` and `docs/guide/connect/company-slack.md` (the agent's deny-list step and the "That is not a host name." line go; per `docs/guide/WRITING.md`); `docs/guide/start/company-setup.md` (step 5's "Optionally fill the **Link deny list**" and the bundle description); the `connect/company-slack.md` line in `docs/guide/README.md`; `docs/features/company-setup.md` (`link_deny_hosts`: accepted, no effect); the config reference for `link_fetch_deny_hosts`; `docs/security/surfaces.md` (link-fetch surface removed); `docs/inventory/knowledge-search.md` (KB-04 replaced, guards listed, changelog line citing ask #1168); the "and link summaries" wording in `account-purge.md`, `source-deletions.md`, `chat.md` notes (changelog line each, no contract change).

**Tests:** `make lint-diff`; `scripts/leak-check.sh` over the branch.

---

## Task 6 — Company setup wizard: remove the "Link deny list" step

**Depends on:** none

**Files:** `WatchtowerDesktop/Sources/WatchtowerCore/Services/Company/CompanySetupWizardModel.swift`, `CompanySetupWizardModel+Copy.swift`, `CompaniesZoneModel.swift`, `Services/Connect/CompanyConnectDriver.swift`, `CompanyVendorGuide.swift` (`servicesBody`), `Views/Company/CompanySetupSteps.swift`, `Views/Company/CompanySetupPage.swift` (the step `switch`), `Views/Company/CompanySetupRail.swift` (the doc comment listing the rail), their tests under `WatchtowerDesktop/Tests` (`Tests/Core/CompanySetupWizardModelTests.swift`, `Tests/Core/CompanyConnectDriverTests.swift`, `Tests/CompanyConnectAppStateTests.swift`); the design-shot mock (`Tests/DesignShots/CompanySetupMockCopy.swift`, `CompanySetupMockCopyTests.swift`, `DesignShotFixtures+CompanySetupWizard.swift`, `DesignShotFixtures+CompanySetupLive.swift` — its `.denyList` case and deny-list shots) and the mockups in `docs/design/mockups/company-setup/`.

**Interfaces:**
- `Wizard.Step` loses `.denyList`; the step list is services → ticked vendors → publish in both `CompanySetupWizardModel.steps` and `CompaniesZoneModel`. The persisted id `"deny_list"` still decodes, to `.publish`.
- `CompanySetupDenyListStep`, `denyBody`, `addHostLabel`, `denyInvalid`, the "Link deny list" title, `addHost`, `removeHost`, `hostField`, `hostInvalid` and `isHostName` (if nothing else uses it) are removed.
- `publishSummary` has no "Link deny list" line.
- `CompanyVendorGuide.servicesBody` becomes "Tick what your company has. Each ticked service gets its own step; Publish always follows."
- The mock copy follows the app: `CompanySetupMockCopy.railSteps` without "Link deny list", the new `servicesBody`, the Publish summary without the deny line; the deny copy and the `denyList`/`denyList-invalid` scenes go. `make desktop-shots` regenerates the `company-wizard-*` mockups; the `company-wizard-denyList*` PNGs are deleted; the regenerated PNGs are committed.
- `CompanyConnectDriver`: `deny_hosts` stays in `commonKeys` (accepted) but is neither validated nor applied; `applyDenyHosts` goes.
- `CompanyCLI.denyHosts` (the draft's Codable field) stays, so saved drafts decode.

**Tests:**
- Steps for a draft with two ticked vendors: services, the two vendors, publish.
- Saved progress with step id `deny_list` opens on Publish.
- `publishSummary` has one line per vendor and none for a deny list.
- `CompanyVendorGuideTests`: `servicesBody` equals the new caption. `CompanySetupMockCopyTests`: `railSteps` equals the model's rail names (no deny list) and the deny-copy assertions are gone.
- A connect payload with `deny_hosts` and other fields applies the other fields; `draft.denyHosts` is unchanged; a malformed host in it is not an error.
- `make test-swift FILTER='CompanySetupWizard|CompaniesZone|CompanyConnectDriver'` plus `CompanyConnectAppState|CompanySetupMockCopy|CompanyVendorGuide` (adjust to the existing test class names: `grep -rln 'CompanySetupWizardModel\|CompanyConnectDriver\|CompanySetupMockCopy\|CompanyVendorGuide' WatchtowerDesktop/Tests`), `make lint-diff`, and `make desktop-shots` of the wizard before review.
