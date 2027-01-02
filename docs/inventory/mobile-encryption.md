# Behavior Inventory — Phone encryption (E2E)

> Each item below is a **behavioral contract** that must be preserved.
> Modifying or weakening the protecting test requires explicit approval
> from the owner.
>
> AI assistant: read this file before touching what a hub and a phone send
> each other, how a phone is linked or removed, or where either side keeps
> its keys. Raise a change that would break a guard test or remove a
> contract as a question first.

**Module:** hub: `internal/hub/secure/`, `internal/hub/identity/`, `internal/hub/link/`, `internal/hub/actions/`, `internal/hub/transport/`, `internal/hub/alerts/`, and in `internal/hub/` itself `keys_in_zone.go`, `off_delete.go`, `staged_assets.go`, `icloud.go` and the wipe in `runtime.go`; phone: `WatchtowerKit/Sources/WatchtowerSync/` (`Secure/`, `Replica/`, `Relay/`, `Link/`), `WatchtowerMobile/Sources/App/` (`FileProtection.swift`, `CachingPhoneKeyStore.swift`), `WatchtowerMobile/Sources/Features/Onboarding/`, `WatchtowerMobile/NotifyService/`

How it works: [mobile-companion-encryption.md](../features/mobile-companion-encryption.md) and [mobile-companion-linking.md](../features/mobile-companion-linking.md). "Hub" is the part of the tower, on a Mac or a server, that talks to the phones.

## E2E1 — nothing leaves the hub or the phone unsealed

**Status:** Partial — the phone has no check that refuses an unsealed record, as the hub's transports have, and no test would catch a new kind of record that the phone sends unsealed. No test covers the sealing of a workbench image.

**Observable:** What a hub and a phone exchange (asks, targets, chats, recordings, actions) is encrypted before it goes to iCloud or to the relay. Only the hub and the phones it linked get the keys. The hub's transports refuse a record or a push that the sealer did not make, and a file from outside the sealer's folder. What stays readable outside is metadata: times, rounded sizes, counts, device and hub ids, and the signal record (`sig-…`), which has an opaque name and no content. Full list: [Metadata that stays visible](../features/mobile-companion-encryption.md#metadata-that-stays-visible).

**Why locked:** Apple, the relay operator and anyone who reads their storage would otherwise see the owner's correspondence. One new record kind sent the short way would be enough.

**Test guards:**
- `internal/hub/canary_test.go::TestCanary_NoPlaintextLeavesTheHub`
- `internal/hub/transport/cloudkit/canary_test.go::TestBridgeFramesCarryNoPlaintext`
- `internal/hub/transport/cloudkit/client_test.go::TestClientRefusesUnsealedRecord`, `TestSignalIsTheOnlyUnsealedKindAndOnlyFromTheSealer`
- `internal/hub/transport/relay/transport_test.go::TestRelayTransport_RefusesUnsealedRecord`, `TestRelayTransport_AssetOutsideSealerDirRefused`
- `WatchtowerKit/Tests/WatchtowerSyncTests/RelayFeedChatAttachmentTests.swift::testTheSealedUploadReachesTheHubAsAChatAttachment`

For the phone's actions and recordings see the guards of E2E9.

**Locked since:** 2027-01-01

## E2E2 — a file is sealed as a whole

**Status:** Enforced

**Observable:** Recordings, pictures and other files travel encrypted in chunks, with no readable header. If a chunk is changed, swapped or cut off, the file does not open, and no half-opened file is left on disk.

**Why locked:** A file is the largest and often the most private thing sent. A cut recording that opens as if it were whole would be lost without a word.

**Test guards:**
- `WatchtowerKit/Tests/WatchtowerSyncTests/ChunkedAssetCipherTests.swift::testTheSealedFileCarriesNoPlaintextHeader`, `testSwappedChunksFailAuthentication`, `testTruncationDroppingTheLastChunkFails`, `testFileStreamingMatchesInMemoryAndLeavesNoTempFileOnFailure`, `testFileOutputsAreOwnerOnly`
- `internal/hub/secure/asset_file_test.go::TestDecryptAssetFileFailuresLeaveNothing`
- `internal/hub/secure/record_test.go::TestSealer_AssetMustBeTheSealedFile`

**Locked since:** 2027-01-01

## E2E3 — a record proves who sent it and where it belongs

**Status:** Enforced

**Observable:** Each data record and alert is signed by the hub. What goes between one phone and the hub (actions, answers) is sealed with a key that only those two hold. Every envelope is tied to its hub, sender, zone and wire name: a record that is altered, sealed or signed by another key, or moved to another name does not open. Names of synced items are opaque and sizes are padded, so neither tells what the item is. A format version or cipher suite that the reader does not know is never opened, and nothing falls back to a weaker one.

**Why locked:** Whoever holds the storage could otherwise put an old or foreign record in place of a real one, or learn from names and sizes what the owner works on.

**Test guards:**
- `WatchtowerKit/Tests/WatchtowerSyncTests/EnvelopeTests.swift::testMovingTheEnvelopeToAnotherRecordOrZoneFails`, `testASignatureByAnotherKeyIsRefusedEvenWithTheRightAEADKey`, `testUnknownVersionAndSuiteAreRefusedLoudly`, `testDataAndAlertRequireAVerifier`, `testNonZeroPaddingIsRefused`
- `internal/hub/secure/record_test.go::TestSealer_WireNames`, `TestOpener_RefusesAnotherHubOrSender`, `TestOpener_FrameMustNameItsWireRecord`
- `internal/hub/secure/vectors_test.go::TestEnvelope_StrictParse`
- `internal/hub/secure/frame_test.go::TestInnerFrame_RoundTripAndPadding`

**Locked since:** 2027-01-01

## E2E4 — the QR code carries the hub's keys, and one code links one phone

**Status:** Enforced

**Observable:** The phone takes the hub's public keys from the scanned code, never from iCloud or the relay. The phone's request opens only with the hub's key and that code. A code expires after 10 minutes; a new code cancels an unused older one; a used code is refused to any other phone; one code allows at most three different requests. The hub's answer is signed by the key from the code.

**Why locked:** Keys that came over the network could be swapped by whoever runs it, and a photographed old code must not link a stranger's phone.

**Test guards:**
- `WatchtowerKit/Tests/WatchtowerSyncTests/LinkPayloadTests.swift::testV3RoundTripsAndCarriesTheHubKeys`, `testAnAllZeroHubKeyIsBadEncoding`
- `WatchtowerKit/Tests/WatchtowerSyncTests/SealedBoxTests.swift::testAHelloOpensOnlyWithTheHubKeyAndTheCodesNonce`, `testAKeyboxIsRefusedWithoutTheHubSignature`
- `internal/hub/link/center_test.go::TestANewCodeRetiresThePreviousUnusedCode`, `TestAUsedCodeIsRefused`, `TestAnExpiredCodeIsRefused`, `TestFourthNonceOnACodeIsTooManyRequests`, `TestReRollingTheAgreementKeySpendsTheCodesNonces`, `TestAHelloFailingItsChecksIsDropped`

**Locked since:** 2027-01-01

## E2E5 — the phone's keys stay on that phone

**Status:** Enforced

**Observable:** The phone keeps its keys in the iOS Keychain, for this device only. They do not go to iCloud Keychain or to another phone from a backup. The app does not take a locked Keychain for "no keys" and does not make a new identity then: a link in progress waits, and a new scan asks to try again.

**Why locked:** Synced keys would open the owner's data on any device with the same Apple account. A new identity made while the phone is locked would break the link for no reason.

**Test guards:**
- `WatchtowerKit/Tests/WatchtowerSyncTests/KeyStoreTests.swift::testSecItemAttributesAreThisDeviceOnlyAndNeverSynchronizable`, `testPhoneIdentityIsCreatedOnceAndStoredWhenUnlockedThisDeviceOnly`, `testALockedKeychainSurfacesLockedNotMissing`, `testALockedKeychainNeverCreatesANewIdentity`
- `WatchtowerMobile/Tests/KeychainKeyStoreDeviceTests.swift::testIdentityRoundTripsAndIsNotSynchronizable`

The last test uses the real Keychain and is skipped in a build without the Keychain entitlement; the Kit tests check the attributes the app asks for.

**Locked since:** 2027-01-01

## E2E6 — the hub and the phone stay compatible

**Status:** Enforced

**Observable:** The Go hub and the Swift phone derive the same keys, names and four digits, and each opens what the other sealed. Both are checked against the same frozen files in `WatchtowerKit/Tests/Fixtures/e2e/`. A frozen file is not regenerated to make a test pass: a format change takes a new version or suite number.

**Why locked:** The two sides are updated at different times. If one drifts, a phone that is already linked can open nothing, and linking shows different codes on the two screens.

**Test guards:**
- `internal/hub/secure/vectors_test.go::TestKitVectors_KDF`, `TestKitVectors_Padding`, `TestKitVectors_Asset`, `TestKitVectors_Envelope`, `TestEphemeralRelayKeyMatchesKitVectors`
- `internal/hub/secure/hpke_test.go::TestHPKE_RFC9180A21`, `TestKitVectors_HelloAndKeyboxOpen`
- `WatchtowerKit/Tests/WatchtowerSyncTests/EnvelopeTests.swift::testVectorsMatchTheFrozenFile`
- `WatchtowerKit/Tests/WatchtowerSyncTests/ChunkedAssetCipherTests.swift::testVectorsMatchTheFrozenFile`
- `WatchtowerKit/Tests/WatchtowerSyncTests/E2EKeyDerivationTests.swift::testDerivationsMatchTheFrozenVectors`
- `WatchtowerKit/Tests/WatchtowerSyncTests/E2EPaddingVectorTests.swift::testPaddingVectors`
- `WatchtowerKit/Tests/WatchtowerSyncTests/GoSealedEnvelopeTests.swift::testEveryGoSealedRecordOpensInTheKit`
- `WatchtowerMobile/Tests/LinkingViewModelTests.swift::testThePhonesCodeMatchesTheFrozenHubValue`

**Locked since:** 2027-01-01

## E2E7 — an old record never replaces a newer one

**Status:** Enforced

**Observable:** Each sender numbers its records, and while a phone stays linked the numbers never repeat, also after a restart. If the storage gives back an older version of a record that the reader has already seen, or brings back a deleted record at its last version or an older one, the reader ignores it. A newer version of a deleted record is accepted. The same record delivered twice is harmless. A new link starts with new keys, so the numbers may start again: [Sequence numbers](../features/mobile-companion-encryption.md#sequence-numbers).

**Why locked:** Without it, a broken or hostile storage could bring back an answered ask or an old state of a target, and the owner would act on it.

**Test guards:**
- `internal/hub/secure/record_test.go::TestOpener_RollbackRefusesOlderAndSame`
- `internal/hub/secure/seq_test.go::TestCompareVersion_EpochFirst`, `TestSeqAllocator_FirstIsOneAndCeilingPersistsPerBlock`
- `internal/hub/identity/keyring_test.go::TestKeyring_RollbackGuard`
- `WatchtowerKit/Tests/WatchtowerSyncTests/SeqAllocatorTests.swift::testValuesAreStrictlyIncreasingAcrossARestart`, `testTheCeilingIsPersistedBeforeAValueOfTheBlockIsReturned`
- `WatchtowerKit/Tests/WatchtowerSyncTests/SecureTransportTests.swift::testARolledBackRelayRecordIsIgnoredAndAnIdenticalRedeliveryPasses`
- `WatchtowerKit/Tests/WatchtowerSyncTests/ReplicaEnvelopeTests.swift::testAnOlderVersionOfARecordIsIgnoredAndTheNewerKept`, `testADeletedRecordCannotBeReplayedAtOrBelowItsLastVersion`

**Locked since:** 2027-01-01

## E2E8 — the phone keeps the synced copy sealed

**Status:** Enforced

**Observable:** The phone stores the content of the hub's records and files encrypted, as they came, and decrypts it when it shows it. It checks the hub's signature before it stores a record. A record in a format newer than the app knows cannot be checked: it is kept unopened, and the app asks for an update. Once the phone has been unlocked after a restart, new records are stored sealed also while it is locked, and become readable after unlock. Outside this rule: each record's kind and plain name, the saved copy of chats (`chat-copy.sqlite`) and files waiting to be sent in a chat are not sealed (see E2E17).

**Why locked:** The copy on the phone holds the same content as the tower. Reading the phone's files must not give it away.

**Test guards:**
- `WatchtowerKit/Tests/WatchtowerSyncTests/ReplicaEnvelopeTests.swift::testApplyWhileLockedStoresCiphertextAndIndexesAfterUnlock`, `testASignatureByAnotherKeyIsRejectedAtApplyAndNeverStored`, `testAnEnvelopeOfAnotherHubIsRejected`, `testAnAssetIsStoredSealedAndDecryptedOnRead`
- `WatchtowerKit/Tests/WatchtowerSyncTests/SecureTransportTests.swift::testLockedKeysMakeChangesThrowSoTheTokenIsKept`

**Locked since:** 2027-01-01

## E2E9 — the phone's own queue is sealed before it is sent

**Status:** Enforced

**Observable:** An action is sealed when the owner taps it, and a recording before it is uploaded. A retry sends the same sealed bytes; after a key change it is sealed again under the new key, with the same name and action number, so it still counts as the same action. While the phone is locked nothing is sent unsealed: a recording waits and is sealed after unlock. The plain recording stays on the phone until the tower confirms that it has it, or the owner deletes it.

**Why locked:** Otherwise a retry could send the same tap as a second action, a locked phone could send readable data, and a recording could be lost before the tower has it.

**Test guards:**
- `WatchtowerKit/Tests/WatchtowerSyncTests/ActionOutboxTests.swift::testEnqueueSealsOnceAndTheOverlayReadsTheSealedRow`, `testEnqueueWhileLockedSendsNothing`
- `WatchtowerKit/Tests/WatchtowerSyncTests/SecureTransportTests.swift::testSaveSealedSendsStoredBytesUnchanged`
- `WatchtowerKit/Tests/WatchtowerSyncTests/ActionOutboxOrderedTests.swift::testAResealKeepsTheActionSeq`
- `WatchtowerKit/Tests/WatchtowerSyncTests/RecordingUploaderTests.swift::testARowSealedInAnOlderEpochIsResealedBeforeSending`, `testSealPendingEncryptsTheFileKeepsThePlainAudioAndStoresTheEnvelope`, `testSealPendingWhileLockedKeepsThePlainFileAndSealsAfterUnlock`, `testAFailedEchoKeepsThePlainAndTheSealedFile`, `testReceivedDeletesTheSealedFile`

**Locked since:** 2027-01-01

## E2E10 — the hub guards its keys and changes them on time

**Status:** Enforced

**Observable:** In the builds we ship, the hub's own key is a file that only the owner's account can read; a file with wider rights, or a link in its place, is refused. Keys never appear in logs. While the hub serves phones, the shared keys change every 7 days on the relay and every 90 days on iCloud (earlier after a very large number of records). Old keys are accepted for 7 more days, or until every phone has the new ones, and the relay ones are then erased. A key change cut off by a restart is finished after it. On iCloud, old records do not become safer with time: who gets a phone's or the hub's keys can read them.

**Why locked:** Whoever has the hub's key can read everything the phones get. Regular changes limit how much one leaked key opens. No text in the app may state a fixed limit on what a stolen phone opens.

**Test guards:**
- `internal/hub/identity/filestore_test.go::TestFileStore_RefusesLooserMode`, `TestFileStore_RefusesSymlinkAndMalformed`
- `internal/hub/identity/keyring_test.go::TestIdentityNeverLogged`, `TestKeyring_RotatesAt90DaysOrSeqCap`, `TestKeyring_PreviousEpochAcceptedFor7Days`
- `internal/hub/identity/keyring_relay_test.go::TestKeyring_RotatesAt7DaysOnRelay`, `TestRotationErasesTheHubEphemeral`, `TestEraseExpiredRemovesKeysAtRetentionEnd`
- `internal/hub/identity/rotation_default_test.go::TestRelayRotationAgeIs7DaysInTheDefaultBuild`, `TestRetentionIs7DaysInTheDefaultBuild`
- `internal/hub/rotation_test.go::TestRuntime_ThreeRotationsTwoPhones`, `TestRuntime_RestartAfterRotationRepublishesOnce`, `TestRuntime_RestartMidRepublishSaysResumed`

**Locked since:** 2027-01-01

## E2E11 — turning the phone connection off removes what was published

**Status:** Partial — three leftovers, all sealed or without content: (1) the phones' mailboxes and the `sig-` records are not deleted at off; (2) a record whose save the stop cut off can stay; (3) after an iCloud account change, a failed delete of the prepared files is only logged, not tried again. On iCloud only the policy's off is tested, not the owner's.

**Observable:** When the owner turns the connection off, the hub deletes the records it published for the phones and the sealed files it prepared, and tries again if that fails. It also unlinks every phone, so turning it on again needs a new scan. When the Mac's iCloud account changes, the hub removes the prepared files. On the relay, a phone that the hub knows has no right to read gets no keys in the shared zone; while the hub cannot tell, it leaves the keys in, so a read error never cuts off a paying phone.

**Why locked:** "Off" must mean off. Sealed copies left behind would stay in someone else's storage with no one to clean them up.

**Test guards:**
- `internal/hub/off_delete_test.go::TestOwnerOffDeletesWhatWasPublished`, `TestOwnerOffRetriesAFailedDelete`, `TestOwnerOffThenOnNeedsAFreshPairing`
- `internal/hub/resolve_desktop_test.go::TestPolicy03_DesktopHostWipesWhileTheBridgeRuns`
- `internal/hub/staged_assets_test.go::TestOwnerOffRemovesTheStagedAssetsAndTheirDescriptors`, `TestAnICloudAccountChangeRemovesTheStagedAssets`
- `internal/hub/keys_in_zone_test.go::TestFreePhoneOnRelayIsNoReaderSoNoKeysInZone`, `TestLapsedPhoneOnRelayHasNoKeysInZone`

**Locked since:** 2027-01-01

## E2E12 — the hub acts only on a linked phone's own action, once

**Status:** Enforced

**Observable:** An action or a recording is applied only when it opens with the key of a linked phone and names that same phone. A phone cannot act for another phone or unlink it. An action delivered twice takes effect once. An action past its age limit (7 days, less for some kinds), or from a phone whose clock is over 5 minutes ahead, is not applied, and the phone is told. A record that does not open is never applied. The hub answers it in one case only: a linked phone's next action under keys the hub no longer holds gets a request to send it again. A change to the link itself (`device` record) on iCloud must also come from the right iCloud account; actions and recordings have no such check, the phone's key protects them. Details: [The device gate](../features/mobile-companion-encryption.md#the-device-gate-internalhubactions).

**Why locked:** An action can answer an agent or start a session on the Mac. A stranger's or repeated action would do work the owner did not ask for.

**Test guards:**
- `internal/hub/actions/processor_test.go::TestPayloadNamingAnotherDeviceFailsNotLinked`, `TestRecordInAnotherPhonesMailboxDropped`, `TestActionOlderThan7DaysExpires`, `TestClockSkewOver300sExpired`, `TestRepeatOfPrunedSeqIsNeverApplied`, `TestTokenExpiredResyncAppliesNothingTwice`
- `internal/hub/actions/phone_resend_test.go::TestResendOfIdenticalBytesAsANewVersionIsAppliedOnce`
- `internal/hub/actions/cloudkit_test.go::TestARecordWhoseSenderDiffersFromItsNameIsDropped`
- `internal/hub/actions/recording_test.go::TestRecordingUploadWithoutAMatchingDeviceFailsDeviceNotLinked`
- `internal/hub/actions/epoch_test.go::TestOldEpochActionGetsResendFromOncePerRecordVersion`, `TestOldEpochRecordThatIsNoNextActionIsDropped`
- `internal/hub/actions/device_record_test.go::TestDeviceRecordCreatorCheck`
- `internal/hub/actions/device_record_relay_test.go::TestDeviceRecordOnTheRelayNamingAnotherPhoneIsDropped`, `TestDeviceRecordCloudKitStillChecksTheCreator`
- `internal/hub/actions/twins_test.go::TestAnActionWhosePayloadNamesAnotherRecordIsIgnored`
- `internal/hub/rotation_test.go::TestPermissionAnswerAcrossARotationAppliedOnce`

The age and clock tests read the limits from the code, so they do not notice a changed number.

**Locked since:** 2027-01-01

## E2E13 — no phone gets keys before the owner says yes

**Status:** Enforced

**Observable:** After a scan, the phone and the tower show the same four digits. The hub gives the phone its keys only after the owner confirms that request. If another request took its place, or the code ran out, the "yes" gives nothing. On iCloud, a request written by another account than the one it names never reaches the owner; someone else who has a valid code and was let into the shared zones does, and the owner's "no" stops them. The right to type into sessions is stored as asked for, not given.

**Why locked:** The four digits are the only check that the phone on the other end is the owner's. Keys given too early cannot be taken back.

**Test guards:**
- `internal/hub/link/center_test.go::TestConfirmSealsKeyboxWithGrantAndKeys`, `TestConfirmAfterExpiryOrUnlinkSealsNoKeys`, `TestAConfirmForAReplacedRequestIDIsCodeChanged`, `TestTypingRequestIsStoredNotGranted`
- `internal/hub/link/twins_test.go::TestGroundKeysDoNotReproduceTheOwnersCodeBecauseTheHubDrawsTheNonceAfterTheHello`
- `internal/hub/link/cloudkit_test.go::TestWrongCreatorGetsNoKeys`, `TestAStrangersPrivateHelloNeverWaits`, `TestASharedHelloFromAnotherCreatorGetsNoAnswer`
- `WatchtowerKit/Tests/WatchtowerSyncTests/E2EKeyDerivationTests.swift::testSASIsFourDigitsAndChangesWithEveryTranscriptInput`, `testTheSASOfFixedKeysIsSpreadByTheConfirmNonce`

**Locked since:** 2027-01-01

## E2E14 — a removed phone reads nothing new

**Status:** Partial — if the Keychain refuses to delete a hub's keys at Unlink or Forget, the app only logs it and does not try again, so some of the keys can stay on the phone. No test covers that failure.

**Observable:** When a phone is removed, the hub changes the keys in the same step and gives the new ones only to the phones that stay. For 7 days the removed phone is told of it by an answer without keys; its actions are refused, and its old code does not link it again. After removal on the tower the synced copy it already had stays readable on that phone, but the saved chats go; Unlink or Forget on the phone deletes the keys. A save already on its way at the moment of removal can still arrive under the old keys.

**Why locked:** Removing a lost or sold phone is the owner's only way to cut it off. If the keys stayed the same, the phone would go on reading.

**Test guards:**
- `internal/hub/link/center_test.go::TestUnlinkWritesRevokedKeyboxAndRotates`, `TestKeyboxesNeverSealTheUnlinkEpochToTheUnlinkedPhone`, `TestARemovedPhoneIsNotLinkedAgainByItsOldCode`
- `internal/hub/link/relay_test.go::TestRemovedPhoneLeavesReaders`
- `internal/hub/identity/keyring_test.go::TestKeyring_RotateWithRollsBackTogether`
- `WatchtowerMobile/Tests/LinkingViewModelTests.swift::testUnlinkAndForgetDeleteTheHubsKeysAndARemovalKeepsThem`

**Locked since:** 2027-01-01

## E2E15 — a link from before encryption is not carried over

**Status:** Partial — no test checks that the drop at launch keeps the unsent recordings. The code does keep them.

**Observable:** A phone linked before encryption has no keys. At launch the app drops that link and asks to scan a new code. The old unencrypted copy and unsent unencrypted actions are deleted, not sent. Recordings that the tower does not have yet are kept, except one too large to send; if they cannot be read at that moment, the old files wait for the next launch.

**Why locked:** A link that went on without keys would keep the unencrypted way alive. The recordings are the owner's only copy, so they must survive.

**Test guards:**
- `WatchtowerMobile/Tests/LinkingViewModelTests.swift::testALinkWithoutKeysIsDroppedWithTheReScanNotice`
- `WatchtowerMobile/Tests/AppRootWiringTests.swift::testALinkWithoutKeysIsDroppedAtLaunchWithTheReScanNotice`
- `WatchtowerKit/Tests/WatchtowerSyncTests/ReplicaEnvelopeTests.swift::testAFormatOneStoreIsWipedOnOpenButKeepsTheRecordingLedger`
- `WatchtowerKit/Tests/WatchtowerSyncTests/ActionOutboxTests.swift::testAPlaintextOverlayRowFromBeforeE2EIsDroppedOnOpen`

**Locked since:** 2027-01-01

## E2E16 — the phone trusts only the answer to its own scan

**Status:** Enforced

**Observable:** The phone shows the four digits only when the hub's answer names the code of this scan. Linking finishes only on an answer that is new since the scan and not older than the code, so one left from an earlier link does not finish it. If the phone's identity is gone in the middle, linking ends; the phone does not make a new one.

**Why locked:** The owner compares the digits by eye. Digits from another request would make the check worthless.

**Test guards:**
- `WatchtowerMobile/Tests/LinkingViewModelTests.swift::testThePhoneShowsNoCodeBeforeTheHubsNonceArrives`, `testAWaitingKeyboxOfAnotherCodeShowsNoCode`, `testAStaleLinkedKeyboxIsNotThisScansConfirmation`, `testAConfirmedKeyboxStoresKeysAndLinks`, `testAResumeWithoutTheDeviceIdentityEndsWithoutCreatingOne`

**Locked since:** 2027-01-01

## E2E17 — a locked phone gives up its keys in memory, and its files have iOS protection

**Status:** Partial — no test runs on a real iPhone, and the simulator keeps no protection class, so the tests see only which class the app asks for. That iOS then refuses the files on a locked phone is not checked. No test checks the class of files waiting to be sent in a chat. A linking in progress keeps the phone's own keys in memory through a lock, until it ends.

**Observable:** When the phone locks or the app goes to the background, the app drops the keys it holds in memory. Its stores and recordings folder open only after the first unlock since the phone was turned on; the recording in progress is protected once it is closed. The saved copy of chats is readable text and has only this protection: after the first unlock, iOS no longer hides it.

**Why locked:** A lost phone is the likeliest way to lose this data. The lock is what stands between the finder and the owner's work.

**Test guards:**
- `WatchtowerMobile/Tests/CachingPhoneKeyStoreTests.swift::testTheLockAndTheBackgroundDropEveryCachedKey`, `testALockedReadIsNotCached`
- `WatchtowerMobile/Tests/RecordingUploadWiringTests.swift::testFileProtectionClassesAreSetOnTheDirectoriesAndTheCapture`
- `WatchtowerMobile/Tests/ChatAttachmentAndCopyTests.swift::testTheCopySurvivesARelaunch`

**Locked since:** 2027-01-01

## E2E18 — a notification carries sealed text, and its helper holds only the alert key

**Status:** Partial — no test runs the extension itself (`WatchtowerMobile/NotifyService/NotificationService.swift`), so the generic text on a failure is not checked.

**Observable:** The text of an ask notification travels encrypted, through Apple too. The notification extension on the phone opens it with a separate key that opens alerts and nothing else. If it cannot open the alert, the phone shows the generic text.

**Why locked:** Notifications pass through Apple's servers, and the extension works while the phone is locked. It must not be a way to the rest of the data.

**Test guards:**
- `internal/hub/transport/relay/alerts_test.go::TestSendAlertSendsTheEnvelopeOnly`, `TestSendAlertRefusesAnUnsealedPush`
- `internal/hub/secure/alert_push_test.go::TestAlertPushOpensUnderTheFixedWireName`, `TestZeroPushIsNotSealed`
- `internal/hub/secure/record_test.go::TestSealer_SignalOnlyForAnAlert`
- `WatchtowerKit/Tests/WatchtowerSyncTests/AlertOpenerTests.swift::testAnAlertOpensWithTheAlertKeyOnly`, `testTheAlertStoreHoldsNoDataOrMetaKey`
- `WatchtowerKit/Tests/WatchtowerSyncTests/GoSealedEnvelopeTests.swift::testGoSealedAlertPushOpensWithAlertOpener`
- `WatchtowerMobile/Tests/KeychainKeyStoreDeviceTests.swift::testTheKeychainGroupsAreOrderedPrivateFirstAndTheExtensionHoldsOnlyAlerts`

**Locked since:** 2027-01-01

## Changelog

- 2027-01-01 (final review, #4182; owner approval: ask #3563): **E2E7** text only: a deleted record is refused at its last version or below; a newer version is accepted, as the guard test checks; no guard relaxed.
- 2027-01-01: file created. E2E1–E2E18 write down existing rules; no code or test changed. Twelve are Enforced. Six are Partial (E2E1, E2E11, E2E14, E2E15, E2E17, E2E18): each names what the code does not do yet or what no test checks. The numbers come from the encryption work of 2026-10, and the linking note already named E2E4, E2E13, E2E14 and E2E16. Approved by the owner on 2027-01-01.
