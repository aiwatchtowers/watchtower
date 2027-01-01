# Inbox core: approval cards and legacy cards

How the Inbox feed (`internal/inboxfeed`, [inbox-core.md](inbox-core.md)) builds the cards that are not plain automation artifacts.

## Needs approval (APPROVAL-01)

`approvals.go` works over `db.ReadNeedsApprovalTx`, read in the feed's transaction: the open approvals, the due reminders, every automation's open `action:<id>` and `reminder:<id>` artifacts, the `needs-approval` built-in's state and the settled rows.

- **Open** is `db.AwaitingOwnerClause`: pending, or failed and not dismissed by the owner.
- **The pick.** The recipe's card draws an approval only when all four hold; otherwise the native card does:
  - `approval-cards` is on and the built-in is not stopped;
  - its latest finished run did not fail;
  - the built-in's own artifact for the approval exists (another automation's never draws one);
  - the artifact was written at or after the approval's last change.
- A built-in artifact whose approval is not open is drawn in no folder and counted in none.
- **Order:** notices, the native cards, the recipe's cards, then the settled rows (approved or executing, newest created first), drawn natively and never counted. Open approvals go oldest created first, actions before reminders on a tie.
- **Dismiss, not Retry.** A failed row of a `tools.Tool.NoRetry` tool (`propose_inbox_route`) or of a removed tool offers Dismiss only; `inboxfeed.RetryAction` refuses it.
- Guards: `TestApproval01_NativeCardWhenRecipeOff`, `TestApproval01_NativeCardWhenBehind`, `TestApproval01_ClosedNeverDrawn`.

**Cards.** Every approval card is unread. Its title is the first line of the action's reason (an `Asked by: …` line is never the title), else its tool; a reminder's note, else "Reminder".

- A native proposal is `a<id>`: `source_line` is the run label, or "Assistant proposal"; `content_hash` is the args' SHA-256. A native reminder is `r<id>`, stamped with its due time.
- A recipe's card is the artifact `o<id>`. It names its proposal in `approval.action_id`, and an `approval` act must name `a<action_id>`, never a row of the card's document (`TestNeedsApproval_RecipeCardNamesItsProposal`).
- `ProposalCards` builds the same native cards for a chat record (the phone's Tune sheet and Watchman chat), so Approve works there before the Inbox record arrives. It clips as the phone feed does (`TestProposalCardsMatchTheInboxCard`).

**`approval`** (`approvaltext.go`) is what the card says:

- `title` and `summary` (lines joined by `\n`) as the Mac's reading pane draws the proposal. A pending `save_automation` reads "Save automation <name>" with For, When and It may; a later one has its scope, file, permissions (widening ones marked "+ "), outputs, budget and concurrency.
- `args_display` and `args_complete` are the args a card off the Mac shows (`tools.ArgsDisplay`, at most 4000 characters). `edit_on_mac` is set on a pending Slack send, connector call or `save_automation`.
- `recipient` is a `send_slack_message` draft's addressee, empty when it does not resolve to one.
- `rule_saved` and `rule_error` are the outcome of Allow always.
- A `save_automation` past pending carries its recipe disclosure: `recipe_text` for a new recipe, `diff` lines for an edit. `recipediff.go` computes the diff as Swift's `difference(from:)` does. With `Clip` each is cut to 16 KB and `recipe_clipped` is set.
- An Inbox target button's newest proposal carries `target`, `target_note` and `target_until` (the button's state). An older one is `superseded` and offers no Retry.

**Approval group.** Open proposals of one `watchtower mcp --targets` connection carry `approval_group {key, client}` for Approve all ([inbox-core-writes.md](inbox-core-writes.md)). `client` is display text only.

## Legacy cards

`legacy.go` carries each older Inbox entry as a `legacy` root card whose `legacy` section lists its rows with the words of the Mac's list row (`title`, `subtitle`, `preview`, `stamp`, `unread`, `high`). The Mac keeps drawing their panes with its own views.

**Morning brief** (`brief-<date>`, at most one root card, or the day the client asked for). Its first lines, `legacy.short`, are in [inbox-short-brief.md](inbox-short-brief.md).

- It is today's day; else today's placeholder (the owner is known, today has neither briefing nor plan, and the briefing or day-plan feature is on); else the newest past day while it is unread or older days exist, so History keeps an entry point. A single read day lists nothing. A plan made for a later day is never the root.
- A past root card shows its unread dot but counts 0: only today's briefing counts.
- `legacy.history` lists past days, newest first, 30 a page (`dayPage`), never the card's own date. `history_more` says an older page exists; `FeedRequest.history_before` asks for the days strictly before a date, and a value that is not a date asks for the first page.
- A day with no parseable time is stamped at its date's first instant in the client's zone, never epoch 0 (`TestLegacy_HistoryUnparseableTime`).
- A past day opens through `Day`. A day with neither briefing nor plan stays unlisted, so the Mac never lists a row Go did not list (`TestLegacy_OpenDayListedOnlyWithARecord`).
- Items are the day plan's (`plan_item` refs, time blocks first); `attention` is the briefing's list. `ref_facts` are those items as rows, each shown and never waiting, so the phone's plan rows open and check. The hub keeps only the facts of the rows it draws (`inboxlegacy.BoundFacts`), so an oversized plan stays a brief (`TestInboxSource_OversizedPlanStaysABrief`).
- The phone gets the first seven History days as `inbox_brief_day-<date>` records ([go-hub.md](go-hub.md)).

**The others:**

- **Track my threads** (`tracks`) while a track exists, stopped ones included: active tracks newest first, then the stopped ones, then the older ones.
- **Idea finder** (`ideas`) while an idea exists or the `idea-finder` built-in is indexed: the ideas to judge first, then the rest newest first, then the older ones. What makes a track or an idea older: [inbox-clearing.md](inbox-clearing.md).
- **Messages** (`messages`) while it stands in for Waiting for me and has a message.
- **Thread briefs** (`thread-brief-<id>`): one card per `brief_context` applied in the last 24 hours, never unread.
- **Watchman** (`watchman`) once a workbench was turned on for Watchman or any `watchman_items` row exists. The preview counts every waiting item of every night; it is unread while one waits, and never counted in the folder. Nights run 12:00 to 12:00 in `Options.Now`'s zone. Mac only.
