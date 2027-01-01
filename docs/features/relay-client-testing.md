# Relay client: fake relay, twins and the stand

How the phone's relay code is tested: an in-memory relay for the normal suites, and scripts that run the same tests against a local copy of the real relay. Overview: [relay-client.md](relay-client.md).

## `FakeHostedRelay`

An in-memory relay (`WatchtowerKit/Sources/WatchtowerHostedRelayTesting`) that follows the relay repo's `proto/README.md` at the proto pin, and the Worker's code where the README is silent. It is thread-safe and runs on `ManualRelayClock`, so TTLs run when a test advances the clock. It provides:

- HTTP, socket and blob seams;
- faults (`FakeHostedRelay+Faults.swift`): failed ops, refused dials, deploy, displace, crash (also after a given op), restart, no pongs, a silent subscribe, expired sessions;
- accounts, entitlements, pairing and `submit_transaction` over `FakeHostedRelay.fakeJWS` payloads (unsigned, a fixed 30-day period; `billingConfigured = false` answers "not implemented"; the real relay refuses such payloads);
- `delete_account`: the phone's register, login and ops answer `ACCOUNT_DELETED` for 35 days, its socket closes with 4403, and its Macs keep their slots with "not paying". Under `failDeletionFlag` the first call commits and answers `UNSPECIFIED`, other ops answer `NOT_FOUND`, and the repeat answers `Ok`;
- App Attest in `enforce` mode. Test-only MAC devices pass through an exempt list, as the relay exempts its probe devices.

It does not model rate limits, phone traffic, APNs (`send_alert` answers `Ok` after its rule checks), the Hello and session-expiry timers, the end of a deleted account's read window, the attachment settle and orphan timers, the 1009 frame close, or signed blob URLs. StoreKit sits behind `RelaySubscriptionStore` and is tested with `SKTestSession` on the phone.

`RelayStandControl` is what a test may do besides the protocol (entitlement, account, pair, expire mailboxes): the stand's `/dev/*` endpoints. The fake implements it in memory, `HTTPRelayStandControl` calls it on the stand.

## Twins

- **Client and transport.** `HostedRelayClientScenarios`, `HostedRelayConnectionTests`, `HostedRelayClientTests` and `HostedRelayTransportTests` twin the Go tests. A twin keeps the Go name with a lower-case prefix: `TestRetryOnUnavailable` is `testRetryOnUnavailable`.
- **Sim.** `RelaySimOrderTwins` and `RelaySimSwitchTwins` run the relay sim's rules on a test-only Swift port of its model (`SimPhone`, `SimHub`, `SimWorld`). The phone's relay leg is the real transport and client; the CloudKit leg is `InMemoryCloudTransport` behind `SimCloudKitLeg`. `RelaySimCensusTests` checks that every test of the relay's `sim/sim_interop_test.go` has a twin of the same name.
- Every scenario class runs on a `RelayBackend`, the fake by default. The `*InteropTests` subclasses in `Interop/HostedRelayInteropTests.swift` rerun them on the stand, and `RelaySocketInteropTests` checks the production dialer there. Without `WATCHTOWER_RELAY_INTEROP_URL` every interop test skips.
- Scenarios that need the fake's faults, limits or clock, or the server down, skip on the stand and say why (`requireFake`, `SimWorld.fake`). The relay's own suite proves their server half.

## Scripts

There is no relay CI job; these are run by hand, one at a time (they share the port).

| Command | What it runs |
|---|---|
| `make relay-interop-kit RELAY=../relay` | The Kit's `*InteropTests` against the stand (`scripts/relay-interop-kit.sh`) |
| `make relay-interop-kit-hub RELAY=…` | The Kit phone against the Go hub, relay only: `TestInterop_KitPhone` (build tag `interop`) beside `KitGoHubInteropTests` |
| … `RELAY_INTEROP_DESKTOP=1` | The Go hub as a Mac's desktop host on both transports: the switch both ways |
| … `RELAY_INTEROP_ROTATION=1` | Weekly key rotation (`TestInterop_KitPhoneRotates`); implies the desktop run |
| … `RELAY_INTEROP_UPGRADE=1` | The first upgrade of an iCloud link (`TestInterop_KitPhoneUpgradesOnCloudKit`); implies the desktop run, excludes rotation |
| `make relay-interop RELAY=…` | The Go hub's own interop |
| `make relay-interop RELAY=… KIT=1` | `GoHubInteropTests`: the built CLI as a live headless hub, with the typing and session grants |

- **Needs.** Node with `npx`, `curl`, `openssl`; the Kit runs need Xcode, the hub runs Go with cgo. When `<relay>/worker/node_modules` is missing, the Kit scripts (`relay-interop-kit.sh`, `relay-interop-kit-hub.sh`) run `npm ci` there; `make relay-interop`, also with `KIT=1`, stops and asks for it. Nothing else is written to the relay checkout.
- **The stand** is `wrangler dev` in its own process group on fresh state in a temp dir, `RELAY_ENV=dev`, attestation off, a random session secret. The Kit sends `FakeAppAttest` bytes through the same register and login code.
- **Fixed port** 8787 (`RELAY_INTEROP_PORT`): the relay checks the origin signed into `register` and `login`, so it must be known before the start. A port already held is refused.
- **Raised limits.** `REGISTER_LIMIT` in a copied `wrangler.jsonc` (every test registers devices from one address) and the per-device ops bucket (`RELAY_OPS_PER_SECOND`, `RELAY_OPS_BURST`). With the default bucket a fast machine is refused mid-twin, the pass reads nothing and the twin ends early. `RelayStandConfigInteropTests` pins it.
- **Cleanup.** Every process group is killed and waited for on exit, failure, SIGINT and SIGTERM; the temp dir is removed unless `RELAY_INTEROP_KEEP=1`. `RELAY_INTEROP_FILTER` overrides the Kit script's test filter.
- **Relay commit.** Use the checkout at the proto pin: a later relay can refuse the Go hub's `register`. The scripts warn when `HEAD` differs from the pins.

### CI mode

```
RELAY_INTEROP_CI=1 WATCHTOWER_CHECKOUT=<watchtower checkout> bash <watchtower checkout>/scripts/relay-interop-kit.sh <relay checkout>
```

- `WATCHTOWER_CHECKOUT` is the checkout to test (default: the script's own repo). It must hold a `Makefile` and `WatchtowerKit/`.
- `RELAY_INTEROP_CI=1` never prompts: stdin is `/dev/null`, the tests' output goes to stderr at the end, and the last stdout line, printed once on every exit path, is `relay-interop: passed=N skipped=M failed=K`.
- The exit code is non-zero on any failure, and 1 when no test passed or failed. A build error or a timeout has `failed=0` and a non-zero exit. Give an unattended run a timeout.
- `scripts/tests/test-relay-interop-kit-ci.sh` and `scripts/tests/test-relay-interop-kit-hub.sh` run the scripts against stubs (`make test-scripts`).

## The desktop run

- `startDesktopHub` (`internal/hub/interop_desktop_test.go`) runs `Run` as a desktop host: the relay on the stand through a wire tap, CloudKit through the real bridge client over a `bridgefake`.
- `serveCloudKitLoop` serves that fake's phone side on `127.0.0.1` behind a per-run token. The Go test writes the URL and the token to `ck.url` (mode 0600) in the handoff folder. `TestLoopbackRefusesWithoutTheToken` and `TestLoopbackListensOnLoopbackOnly` pin the boundary.
- `LoopbackCloudTransport` (`WatchtowerHostedRelayTesting`, linked by no app target) is the Kit phone's iCloud leg over it. It refuses a record with an asset.

`TestInterop_KitPhoneFollowsASwitch` (Go) and `testKitPhoneFollowsBothWays` (Kit) cover, in order:

- two phones link over iCloud; the first upgrades to the relay, and the free phone's claim of its relay id is refused;
- the phone follows, and its unechoed actions are applied once;
- the switch back is followed by the marker alone, and a waiting alert is signalled again;
- a second switch to the relay at once is refused `too_soon`;
- an action sealed in a dropped epoch is resealed through `resend_from` and applied once;
- the account expires and the hub falls back to iCloud;
- no canary text appears in any tapped stream.

The handoff files are listed at the top of the Go test's section in `internal/hub/interop_kit_test.go`.
