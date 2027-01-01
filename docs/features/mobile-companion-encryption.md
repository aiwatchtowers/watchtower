# Mobile: end-to-end encryption

Part of [mobile-companion.md](mobile-companion.md). Every record that a hub and a phone exchange is sealed with keys that exist only on the host and on the linked phones, on iCloud and on the relay alike. Spec: `docs/superpowers/specs/2026-10-12-mobile-e2e-encryption-research.md`. Linking, key rotation and removal of a phone: [mobile-companion-linking.md](mobile-companion-linking.md). Contracts E2E1–E2E18: [inventory](../inventory/mobile-encryption.md).

Code: `WatchtowerKit/Sources/WatchtowerSync/Secure/` (phone) and `internal/hub/secure`, `internal/hub/identity` (hub).

## Threat model

**Covered**

- Apple, the relay operator and a share participant see ciphertext, whether or not Advanced Data Protection is on. So does somebody who holds the Apple ID or iCloud Keychain: no key is synchronizable or backed up.
- None of them can forge a phone action or a hub record. A swapped, replayed or rolled-back record fails authentication or is ignored as stale.
- A photographed QR alone cannot link a phone ([linking](mobile-companion-linking.md#the-code)).
- A phone removed on the Mac reads nothing published later. One edge: a save already on its way when the epoch rotated can still land once under the old epoch. The hub does not record it, and the next cycle publishes again under the new one.

**Not covered**

- A stolen unlocked phone, malware on the phone or on the Mac (the Mac holds the plaintext), the OS, CryptoKit and the Keychain.
- **No forward secrecy on an iCloud link.** Its relay keys are static X25519 pairs and the epoch is only an HKDF label. Whoever kept the ciphertext and later extracts a phone's `dev_kx` opens every recording and action that phone ever sent, and every keybox, so the content of all those epochs. A leaked `hub_kx` does the same for every phone. Relay links draw fresh ephemeral keys each week instead; what that does and does not bound: [relay-client.md](relay-client.md).
- **`K_alert` is readable after the first unlock**, because the notification extension opens alerts on a locked phone. With access to the owner's CloudKit, it reveals the title, workbench name and kind of every open alert.
- Availability: records can be deleted, withheld or delayed. The phone can only notice staleness. Shared iCloud zones have no per-record ACL, so a participant can trample other phones' records (denial of service only).
- Metadata, listed below.

## Keys

- **Suite 1** (CryptoKit): X25519, Ed25519, HKDF-SHA256, ChaCha20-Poly1305 and HPKE over them (`SealedBox.ciphersuite`). Suite `2` is reserved for a hybrid ML-KEM wrap. An unknown version or suite is refused and leads to "Update Watchtower".
- **Hub:**
  - `hub_sig` (Ed25519) signs every data-zone envelope, keyboxes too.
  - `hub_kx` (X25519) receives hellos and derives the relay keys.
  - `K_meta` makes record names.
  - Per epoch: `K_data` for content, `K_alert` only for work alerts.
  - Per phone, epoch and direction: a relay key, `KeyDerivation.relayKey` with the link nonce as salt. The epoch is in the HKDF info, so a rotation changes these too.
- **Phone:** `dev_sig` and `dev_kx`. `device_id` is a UUID made of the hash of the public `dev_sig` (`KeyDerivation.deviceID`), written in upper case; the hub compares without case.

### Where the hub keeps them

- `hub_sig`, `hub_kx` and the wrap key: one 0600 file `<hub dir>/identity.key` (`identity.FileStore`), on every kind of host. Why not the Keychain: [go-hub.md](go-hub.md). The data root is out of Time Machine.
- `K_meta` and the epoch keys: `hubstate.db`, sealed under the wrap key, so a rotation is one SQLite transaction.
- `identity.Keyring` holds the epochs and hands out sequence numbers. There is one per sidecar; `hub.lock` keeps a second hub out.
- The identity is deliberately not backed up: **a new Mac is a new pairing.**

### Where the phone keeps them

- `KeychainPhoneKeyStore` (the Kit's `KeychainHubKeyStore` is the hub's side), every item `ThisDeviceOnly`, never synchronizable, always in an explicit access group.
- Secrets (the device identity and each hub's `HubLinkKeys`) are readable only while unlocked. The non-secret device id and the hub's public signing key are readable after the first unlock, so that a locked phone can verify signatures.
- Only `AlertMaterial` (alert keys and the hub's public key, no data keys) goes to the group shared with the notification extension.
- The app reads through one `CachingPhoneKeyStore`. It drops everything when the app resigns or the device locks, never caches a failed read, and cannot put stale keys back after a drop.
- A write is update-or-add, never delete-then-add, so a failed write cannot destroy a key. Creation is add-only: the loser of a race loads what the winner stored. A locked keychain is its own error (`KeyStoreError.locked`), never "absent".

### Sequence numbers

`SeqAllocator` persists the ceiling of a block before it uses the block, so a crash skips ahead and never reuses a number. 0 means "none". The phone carries its ceiling to a rebuilt session of the same hub and stores it at once (`HubSession.persistSeqFloor`). Numbers that restart anyway (a reinstall, or an unlink and then a relaunch) are absorbed at the next link: `link.Center.Confirm` deletes the phone's `relay_seen` rows, which protect nothing once the nonce is replaced.

## The envelope

- **Header, 68 bytes:** `"WTE"`, version, suite, flags (signed, has asset, padded), hub id 16, sender id 16, epoch u32, seq u64, nonce 12, class u16, body length u32. Then the body, then a 64-byte signature when signed.
- **The header plus zone and wire record name is the AAD** (`EnvelopeContext`), so a record moved to another name or zone does not open.
- **Classes** (`EnvelopeClass`): `data` and `alert` (signed by the hub), `keybox` (HPKE to the phone, signed), `hello` (HPKE to the hub, signed by the phone), `relayToHub`, `relayToPhone`. `EnvelopeSealer.openSymmetric` refuses an unsigned `data` or `alert` envelope, and one opened without a verifier.
- **Inner frame** (`InnerFrame`, encrypted): kind, plain id, notify level, optional asset descriptor, payload, zero padding to 256 B, 1, 4, 16 or 64 KiB, then to multiples of 64 KiB. An envelope is at most 900 000 bytes (`Envelope.maxBytes`, `secure.MaxEnvelopeBytes`); a record that does not fit unpadded is skipped as oversized.
- **Record names** are 26 base32 characters of an HMAC under `K_meta` (`KeyDerivation.recordName`). Fixed names that hold no secret: `heartbeat`, `keybox-<device_id>`, `hello-<device_id>`, `sig-<wire name>`. The hub keeps the wire name beside the plain one in `slice_state.wire_name`.
- **On CloudKit** the record type is `WatchtowerEnvelope`, `kind` is always `"wt"`, and the envelope is an encrypted value. `modifiedAt` is in the clear.

### Assets

`ChunkedAssetCipher` seals each asset under a fresh random key in 1 MiB chunks, streamed with one chunk in memory. The last chunk is padded, so the size shows whole MiB only. **The sealed file has no plaintext header**: a clear length would cancel the padding. The header travels in the encrypted descriptor and is bound into every chunk. Opening writes a 0600 temp file and moves it. The phone accepts assets up to 20 MiB of plaintext.

### Signals and pushes

- **`sig-` records** (`WatchtowerSignal`, iCloud) are the one plaintext type: no payload, only the opaque name of an alert. Any other shape is dropped as `malformedSignal`.
- **A relay push** is the alert frame sealed as class `alert` with the fixed name `alert-push` in the AAD, so the extension opens it without the network, and it never opens under a record's name.
  - Its envelope may not pass 3021 bytes (`secure.AlertPushMaxEnvelope`, from the 4096-byte APNs limit). `Sealer.AlertPush` clips body, then title, then workbench name; the data-zone record keeps the full text.
  - Pinned by `go-sealed.json` (`alertPush`) and `GoSealedEnvelopeTests`.
- On the phone `PushRouting` tells an iCloud push from a relay push, which is either a silent `changes` hint for relay sessions or an inline alert.

## Who seals and who accepts

- **The hub** seals every record through `secure.Sealer`, the one choke point: a transport takes only a `secure.Record` or a `secure.Push`. A record that cannot be sealed is skipped alone. Slice hashes are of the plaintext, since a random nonce makes every envelope differ.
- Staged assets are sealed files in `<hub dir>/assets`, each with a descriptor row in `slice_assets`. Mobile off and an iCloud account change remove both (`internal/hub/staged_assets.go`); off tries again after a failure, the account change only logs it. A crash between file and row reads as "not staged" and is staged again.
- **The phone writes only its mailbox** (RelayZone on iCloud): `device` records, actions and uploads, under its own key. The hub's answers come back under the same pair.
- **The hub opens a phone record** only from a linked phone, in the current epoch or a retired one still in its 7-day grace. What opens under no key is dropped and logged, ids only, with no answer. One exception (`internal/hub/actions/epoch.go`): a record that by its name is a linked phone's next action, in an epoch the hub no longer holds, is answered once with `resend_from`, sealed to that phone. Nothing is applied; the phone seals the action again and sends it. The relay ages its mailboxes out after 14 days; on iCloud the hygiene pass does it, and only while the hub runs: turning the connection off deletes the published data records, not the mailboxes or the `sig-` records.
- **Hygiene, iCloud only** (`Processor.Hygiene`), once a day: every mailbox record over 7 days old with no work left is deleted. That is decided actions, controls, stale hellos, the hub's own records and what does not open. Age is server time, never the sender's `modifiedAt`. An action not yet decided, an upload and any record at a `device` name stay. A failed run is tried again at the next call.
- **One shared mailbox on iCloud.** All phones write one RelayZone, which the hub reads once per pass (`passShared`). A record goes to the phone whose key opens it. When a phone's record fails, that phone's later records wait for the next pass and the other phones' go on. Hellos use up the pass budget, so a flood of them spreads over passes.

### The device gate (`internal/hub/actions`)

- An action or upload is applied only when the phone whose key opened it is the payload's `device_id` and that phone is linked. One that opens under a linked phone's key but names another `device_id` fails `device_not_linked`, told to the phone whose key opened it. A record from a phone that is not linked does not open and gets no answer.
- A `device` record acts only for the phone whose key opened it, so one phone never unlinks another. On iCloud its creator is checked too (`internal/hub/link/device_record.go`): in the shared scope it must be that phone's iCloud user; in the private scope it must be the owner, and a record with no creator passes. Actions and uploads have no creator check; the relay names no creator.
- A payload whose id does not give the record name that the envelope authenticated is dropped before any ledger read, because the ledger and the answer key on that name.

### Rollback and replay

- An ordered hub applies each phone's actions in `action_seq` order ([mobile-companion-kit.md](mobile-companion-kit.md)). The guards below hold with or without order.
- The exactly-once ledger keys on the wire name. The authenticated `created_at` gives the age window (7 days; 24 h for session requests, 10 minutes for Watchman and notification-settings actions), and the ledger outlives it by a day. A `created_at` over 5 minutes ahead of the host is `expired` too (`actions.MaxClockSkew`), so a future date cannot stretch the window.
- A per-record `(epoch, seq)` guard (`relay_seen`) ignores an older version. The same bytes again are harmless. `devices.last_seq` is only a diagnostic. The phone keeps its own marks for the hub's answers 8 days.
- Uploads have no age window, since a real one can be days late. Their ledger row stays while the epoch is accepted, so a replay never finds an empty ledger.
- **A deliberate re-send is not a replay.** Within one epoch every retry of the outbox and the uploader sends the stored bytes, and so does an answer to `resend_from`, which the guard reads as the same version (`internal/hub/actions/phone_resend_test.go`). After a rotation the answer is sealed again under the new epoch: same name and `action_seq`, a newer version.

## The locked phone

- **Receiving works while locked.** `ReplicaStore.apply` needs no secret: it verifies the hub's signature, hub id and class, and stores the ciphertext with `needs_index`. A bad signature, another hub's record or an older version is counted in `rejectedCount`, never stored.
  - `data_seen` remembers the newest version per name across deletions, so a deleted record cannot come back older.
  - A newer format is stored and counted without a signature or version check, since this build cannot read it; it can take the place of a row and never opens. Settings then shows "Update Watchtower on this iPhone: your tower uses a newer format."
  - A record whose epoch keys are missing is stored and opens once its keybox lands, so a batch with both never deadlocks. A key that cannot be read at all aborts the batch and keeps its token.
- **Indexing** (`indexPending()`) opens stored rows and keeps only kind and name in the clear; every read opens the payload again. It runs after a fetch, on unlock (`HubSession.keysBecameAvailable`) and on foreground.
- **Sending:** an action queued while locked fails with `KeyStoreError.locked` before anything leaves. `RelayFeed` keeps its token and reads the answers after unlock.
- **Decoded values** are dropped on lock and in the background (`ReplicaDecodeCache`). A decode that began before the drop returns its value and does not keep it.
- **Screens** keep their last value: `ResilientObservation` does not count a locked read as a failure, and restarts every observation on unlock, because lists silently leave locked rows out.
- **Boot** before the first unlock since a restart waits (`Boot.waitingForUnlock`). Only the link flow ever creates an identity.

## File protection on the phone

`FileProtection` in `WatchtowerMobile/Sources/App/`:

- **After first unlock** for everything background work must reach, ciphertext or metadata: the app group folder, each hub's replica, transport store and recordings folder, the incoming asset stash, and the hold manifest.
- **`completeUnlessOpen`** for plain audio, during capture and after. Plain audio stays on the phone until the tower confirms receipt; only the ciphertext beside it is sent. `received` deletes both, `failed` keeps both, the owner's discard deletes both.
- **Plain content that is readable after the first unlock**, all of it from chats and sending:
  - The offline chat copy, `chat-copy.sqlite` in each hub's folder (`ChatOfflineCopy`), has chat text in the clear: opened and prefetched pages, and messages not sent yet. iOS file protection is its only guard. It goes with the link. What it keeps: [iphone-chat.md](iphone-chat.md).
  - Images and files attached to a message are staged as plain files (`ChatAttachmentPrep.stage`) until the upload is applied or the file leaves the draft.
- The simulator stores no protection class: tests read what was set, and the real attributes need a signed device.

## Metadata that stays visible

- Number of records and their churn per zone, padded sizes, `modifiedAt` and the time of every change.
- The hub id in zone names, device ids in `keybox-` and `hello-` names, and `sender_id`, epoch, seq, class and flags in each header: an observer sees which phone acts and when. One `device_id` serves every hub, so a phone is linkable across them.
- Apple IDs of the owner and share participants, and APNs tokens.
- On the relay: that an alert was pushed and when, never what (each push has one padded size). On iCloud: the appearance of a `sig-` record.
- On the phone: each row's kind and plain name (`owner_ask-42`, calendar event ids), the seen-alert keys, and the scanned code's `LinkRecord` in `UserDefaults`.

## Frozen vectors

- `WatchtowerKit/Tests/Fixtures/e2e/` pins key derivation, names, padding, envelopes, assets and HPKE. **Any change to a fixture is a wire-format change and needs the owner's approval.** `E2EFixtures` regenerates one only with `WT_E2E_REGENERATE=1`, and the test then fails on purpose.
- Signatures are checked by verification, not by equality.
- `internal/hub/secure` reproduces every deterministic vector byte for byte (`TestKitVectors_KDF`, `TestKitVectors_Padding`, `TestKitVectors_Asset`, `TestKitVectors_Envelope`).

## Old formats

- `WatchtowerRecord`, the plaintext record type, is ignored. A plaintext replica on the phone is dropped and fetched again, and its queued actions are deleted with `secure_delete`.
- At launch a link without a hub signing key is removed (`dropUnencryptedLinks`), and an old random device id is deleted (`LegacyDeviceID.remove`).
