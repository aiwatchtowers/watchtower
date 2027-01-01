# Relay client: the phone's side of Relay

Relay is the paid transport between the iPhone and a tower: a hosted server that holds sealed records and pushes changes over a WebSocket, as an alternative to iCloud. This note covers the phone: the Kit's client and transport, and the app's linking, account and screens. The hub's side is in [go-hub.md](go-hub.md). The Desktop app itself never talks to the relay.

Spec: `docs/superpowers/specs/2026-10-29-relay-client-design.md`. The server's contract is the relay repository's `proto/README.md` and `relay.proto` at the pinned commit; the client rules ("sim rule N") are its `sim/README.md`.

## The parts

- [Connection and transport](relay-client-transport.md): HTTPS client, WebSocket, App Attest, zones, resync, ops over the socket, error mapping.
- [Keys, linking, slots and the upgrade](relay-client-linking.md): Keychain items, pairing slots, the link route rule, relay id proofs, moving an iCloud link to Relay.
- [Following the hub](relay-client-follower.md): transport switches on the phone, stores per route, the heartbeat copy, key epochs and weekly rotation.
- [Subscription, payer rules, pushes, timings](relay-client-subscription.md): StoreKit, the claim, screens and banners, what the hub does when nobody pays.
- [Deleting the Relay account](relay-client-deletion.md).
- [Test kit and interop](relay-client-testing.md): `FakeHostedRelay`, the twins, the scripts against the relay's stand.

Related notes:

- [live-link.md](live-link.md): the whole live link, phone to hub.
- [iphone-chat.md](iphone-chat.md): chat is relay-only. The heartbeat says `capabilities.chat: "on"` only on the relay, and only an explicit `"on"` shows the Chats tab.
- [session-chat-feed.md](session-chat-feed.md), "Session open speed": `ChatAnswerChase`, the one caller of `pull(only:overHTTPS:)`.
- [mobile-companion.md](mobile-companion.md), "Transport seam": the protocols both transports implement.

## Kit targets

| Target | Kind | Holds |
|---|---|---|
| `WatchtowerRelayProto` | target, no product | `relay.proto`, generated `relay.pb.swift`, `VERSION` |
| `WatchtowerHostedRelay` | product | client, connection, identity, App Attest, transport, zones, account, pairing |
| `WatchtowerHostedRelayTesting` | product | `FakeHostedRelay`, `FakeAppAttest`, `ManualRelayClock`, `RelayStandControl` |

- They are phone-only. The app (`WatchtowerMobile/project.yml`) links `WatchtowerHostedRelay`; the Desktop links no protobuf.
- `WatchtowerSync` never imports `SwiftProtobuf`, `WatchtowerRelayProto` or `DeviceCheck`. `SeamBoundaryTests.testOnlyTheHostedRelayTargetsImportProtobuf` pins it. The relay's follower policy, secure transport and push wake live in `WatchtowerSync` without it.

## Proto pin

- The Kit's pin is in `WatchtowerKit/Sources/WatchtowerRelayProto/VERSION`: line 1 is the relay commit and its date, line 2 `protoc-gen-swift <tag>`. `RelayProtoPinTests` checks line 2 against the `exact:` swift-protobuf pin in `Package.swift`, because generated code checks the runtime's version at compile time.
- To regenerate: `make relay-proto RELAY=../relay [REF=<commit>]` (`scripts/relay-proto.sh`). It needs `buf`, builds `protoc-gen-swift` from the Kit's pinned checkout, and refuses a dirty or unpinned relay checkout.
- `make relay-go` moves the Go copy (`internal/hub/transport/relay`). The two pins are not forced equal, because their release trains differ; the script prints both. Public CI never regenerates.

## Origin: which build talks to which relay

`WATCHTOWER_RELAY_ORIGIN` in `WatchtowerMobile/Base.xcconfig` is empty in every committed setting; the origins live outside the repository. It reaches `Info.plist` as `WTRelayOrigin`, and `RelayConfig` parses it. Empty, an unexpanded `$(`, an invalid origin, or plain `http` to a host that is neither loopback nor a private LAN address all mean "not configured".

- **Debug:** a developer sets it in the gitignored `Signing.xcconfig` (see `Signing.xcconfig.template`).
- **TestFlight: staging.** `make mobile-testflight` reads the origin from `RELAY_TESTFLIGHT_ORIGIN_FILE` through `scripts/relay-origin.sh testflight` and passes it on the `xcodebuild archive` command line, which beats `project.yml`. A missing or malformed file fails the upload. `RELAY_TESTFLIGHT_DARK=1` uploads without an origin on purpose.
- **App Store: production.** `make mobile-appstore` reads `RELAY_APPSTORE_ORIGIN_FILE` through `scripts/relay-origin.sh appstore`, which has no dark mode and refuses the TestFlight file's origin. It archives into `APPSTORE_OUT`, uploads (`APPSTORE_ARCHIVE_ONLY=1` stops before), and prints the build number to submit. The upload refuses an archive whose `WTRelayOrigin` is not the App Store origin.
- **A TestFlight build is never the App Store build.** Submit only the build `make mobile-appstore` printed. `make mobile-archive` on its own carries no origin.

Guards: `TestNoReleasePhoneBuildSetsRelayOrigin` and `TestOriginAllowanceRefusesALiteral` (`internal/hub/release_guard_test.go`) allow the origin only on those two targets, each read through the script from its own file. `TestRelayOriginScriptValidates` runs the script.

**Release order for a new relay op.** A phone build that carries an origin ships only after production runs a relay that knows the op, checked by `/healthz`, the deployed version and the probe Worker. Privacy texts name a new behaviour only once production has it.

## Availability

`RelayAvailability` is `.off(.notConfigured)` without an origin, `.off(.unsupportedDevice)` when DeviceCheck reports no App Attest, else `.available(origin)`. It is fixed for the process, and the attest check runs only when an origin is configured.

- Both entitlement files carry `com.apple.developer.devicecheck.appattest-environment`, so a signed archive needs App Attest turned on for the App ID.
- **A build without an origin** builds no `HostedRelayClient`, `HostedRelaySession` or `KeychainRelayIdentity`, writes no Keychain item and makes no DeviceCheck call or connection (`testAnEmptyOriginBuildsNoRelayObject`).
- It still reads v4 link codes (a relay-only hub's code is refused with "works over Relay only"), keeps epochs and sends `epoch_ack` to an ordered hub, and runs the follower on CloudKit.
- An unsupported device gets CloudKit (`testAttestUnsupportedStaysOnCloudKit`).

## Failure rules that hold everywhere

- An unknown answer about paying is never read as "not paying", and nothing switches transport by itself because the relay is unreachable.
- Each step of a link, an upgrade, a switch or a deletion is persisted before the next, so a kill resumes where it stopped.
- The relay sees only sealed records. Session tokens, keys, envelopes and signed URLs are never logged.
- On the phone the relay is the truth for accounts and slots; the registry row is the truth for a link's route.

## Limits

- A relay-only link without iCloud has no fallback until a re-link.
- Three towers per subscription.
- The fault scenarios (outage, deploy, crash, 1001 and 4001 closes) are proven against the fake in CI, and against the real server only in local interop runs.
- Each part lists its own limits.

## Code

- Kit: `WatchtowerKit/Sources/WatchtowerHostedRelay/` (`Attest`, `Client`, `Identity`, `Transport`), `WatchtowerKit/Sources/WatchtowerSync/Relay/`.
- App: `WatchtowerMobile/Sources/App/Hubs/` (session, follower, upgrade), `WatchtowerMobile/Sources/App/Relay/` (account, deletion, StoreKit, push registration), `WatchtowerMobile/Sources/Features/Onboarding/` (linking), `WatchtowerMobile/Sources/Features/Settings/` (card, towers, subscription).
- Hub: `internal/hub/transport/relay`, `internal/hub/switcher`, `internal/hub/link`.
