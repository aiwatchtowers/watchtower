# Go hub: reading and writing the phones' mailboxes

Part of [go-hub.md](go-hub.md). How the hub reads each phone's mailbox zone and writes its echoes with few relay ops. The relay limits each device to 50 ops/s (burst 100), and it announces a write to its writer too, so the hub must not answer its own echoes with reads. What an action does is in [go-hub-actions.md](go-hub-actions.md).

## One mailbox per event

- `actions.Processor.PassEvent` reads only the phone's mailbox the event names (its held actions next in line first, as `Pass` does), then writes the queues. An event for any other zone, for the shared `RelayZone`, or from a transport that is not an `EventPuller` runs `Pass`.
- The runtime's 30 s backstop runs `Pass` over every mailbox; an event pass does not move its timer. So a phone whose mailbox read failed is read again at its own next event or at the next backstop.
- An event pass stopped by the batch limit goes on with its own mailbox only (`runPass` runs the same event again, which reads on from the stored token, up to 10 times) and kicks the worker's `Pass` for the other mailboxes at once. So a slow phone never delays another phone's events.

## The event lane

- **What runs there.** The runtime's `eventLane` goroutine (`lane.go`) reads the transports' events. A mailbox zone's write (no error, control, resync or CloudKit bridge flag) runs its `PassEvent` there at once. Any other plain zone write (the hub's own data-zone echoes) ends there. Errors, controls, resyncs, pairing and the bridge's events go to `work()` in order, through a 64-event hand-off; `work()` also keeps the backstop pass, link upkeep, the soon tick and housekeeping.
- A mailbox write may overtake an event that waits in the hand-off. That is safe: a pass reads the current links, so nothing it decides depends on that order.
- **Reachability.** The lane sets it from every event in arrival order (`noteReach`: an error not tied to a zone is unreachable; a zone write or `PullNow` is reachable), so an error still waiting for `work()` never overrides a later write. Link upkeep's resubscription clears an outage only when the relay confirmed it: one the client only queued while disconnected (`transport.ErrWatchQueued`) marks the zone watched and says nothing of reach.
- The CloudKit account read and `SweepShares` run with `work()`'s passes only, because the sweep acts on its due marks outside its lock. `laneMu` guards `lastPass`, the one runtime field both goroutines write.

## Locks of the processor

Lock order: `run`, a mailbox's lock, `mu`, a queue's flush lock.

- **`run`** is shared by passes and `FlushControls`, and exclusive for `Hygiene` and for `PauseFor`'s wait.
- **`boxLock`**, one per mailbox zone, covers read, apply and token move. The lane and the backstop never read one mailbox together and its token only moves forward, while another mailbox's read goes on.
- **`Processor.mu`** is held only while a page's records and the held actions are applied: never across a mailbox write, nor across a read, except the read back of held recording uploads after a restart (`recoverHeld`). A claim's `received` echo is written with `mu` released: the action is begun in the ledger and its mailbox's lock is held, so nothing else decides it.
- **`flushLock`**, one per control queue, covers that queue's writes. An event pass writes its own mailbox's queue only.
- **`LateEcho`** decides under `mu` and writes with `mu` released but `run` held shared, so `PauseFor` returns only after a late echo already past its pause check has written. That write is bounded by `LateEchoWriteTimeout` (30 s); an unwritten echo stays queued for the next pass.
- A pass nudges the slice kinds it applied (`PublishNow`) before it writes the queued echoes, so the slices' save starts ahead of the applied echo's.

## No read when the event says it all

`relay.Transport.PullEvent`. Zone seqs grow by one per write, so the seqs between the stored token and the event's `seq` are exactly the writes not read yet.

- **Already read** (`seq` at or below the token): nothing.
- **All own writes.** When every seq after the token is one the hub's own `Save` got (`OwnWrites`), the pass does nothing at all (`PassReport.OwnEcho`: no read, no queue write, no phone contact stamp, no kick of the other transport's poll). The token passes those seqs with the next read. The seqs are kept in memory, at most 256 per zone; a restart forgets them and the hub reads again.
- **Inline records.** The event carries the records of a save within a 256 KiB framed budget, split by record into several events above it; a relay without the `records_inline` capability sends only a single `record` of a one-record save of at most 64 KiB. When they run without a gap up to the event's seq from the first seq that is not the hub's own, they are applied as one page and the token moves.
- **Anything else is a `Pull` of that zone**: a seq the records do not cover, no inline records (a delete, a merged event, a record over the budget), the resync marker (seq 0), a zone never read. The hub does not look at `HelloOk.capabilities`.
- **An own write never hides another.** An own write whose event overtakes its `Save`'s answer is read, never skipped. A mailbox whose last read stopped on an error is read with `Pull` at its next event, its own writes not skipped (`Processor.unread`), so the hub's own `received` echo of a begun action is read back and settled `outcome_unknown`.

## One save per mailbox

- `flushMailbox` writes the mailbox's queued echoes and controls in one `Save`, in queue order, at most 50 rows per call, and settles each row by its outcome.
- **Folding.** The queued echoes of one record (held and final, received and final) are folded into one row first: the last echo's content at its place, under the last one's precondition when it names a record version, else the latest an earlier one names. So a batch never writes a record twice, and a partly written batch cannot leave an older echo over a newer one.
- **Conflicts.** An echo that meets the hub's own older record is written over it in one more `Save`, together with every later row that landed, so the phone's feed keeps the queue order. A conflict with the hub's own identical record means it landed in an earlier, partly written batch.
- **Refusals.** A `Save` refused as a whole may have written part of the batch: nothing is settled, the first row is marked failed, and the next pass reads the mailbox before it writes again. A whole-batch refusal for good is retried row by row, so only the refused row is dropped.
- The `received` echo of a claim always goes out before its handler runs.

## Relay answers with no code class

`MapError` has no class for some answers.

- `UNSPECIFIED` "internal error" is `relay.ErrRelayInternal`, which is `transport.ErrUnavailable`: a mailbox pass and `set_hub_readers` retry later. Two exceptions: the publisher does not take it as cycle-wide (one op may fail alone, so the other kinds still go), and the alert pusher settles it `expired`/`in_flight`, never resent, because the push may already be queued.
- An HTTP status other than 200 whose body carries no protocol error (an empty 5xx from the edge) is no answer (`client.Do` fails; unavailable), never a success.
- The log classes name the first `relay_internal` and any other unclassed code `relay_<code>` (`relay.CodeClass`).

## Limits

- The daily `Hygiene` holds every pass, the lane's included, while it runs (on CloudKit, its `RelayZone` sweep).
- CloudKit's shared `RelayZone` is read under one lock for every phone.

## Tests

- `internal/hub/relaytest` announces each write per zone as the relay does, to the writer too: records inline with the 256 KiB split, a record over that alone in a bare event at its seq, a delete as one bare event at the zone's last seq, and `HelloOk.capabilities` = `records_inline`. `DisableRecordsInline` makes it a relay without the capability. The relay's merging of a slow recipient's waiting changes is not modelled.
- `TestMeasure_HubLatencyOverTheStand` counts the hub's ops per action and its latency over the local stand.
