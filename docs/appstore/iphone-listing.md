# Watchtower for iPhone — App Store listing

Board #173. Texts for App Store Connect (#178), the App Review notes (#182), the privacy policy's iPhone section (#177, #3352) and the App Privacy / Age Rating answers (#180). Limits are App Store Connect's; counts are in brackets.

This version is for the first App Store release **with Relay and its subscription** (ask #2811, variant B). The earlier draft was written for an iCloud-only build ("no server, nothing collected"); that is no longer true once Relay ships. Export compliance is in [export-compliance.md](export-compliance.md).

**Before submission** (each blocks the release the texts describe):

- A Release archive with the production relay origin (#3348): `make mobile-appstore` builds it with the origin read from a file outside the repo (`scripts/relay-origin.sh appstore`, which refuses the staging origin); `make mobile-archive` still forces `WATCHTOWER_RELAY_ORIGIN` empty and has no Relay, no paywall and no chat. Build it only once production relay answers `/healthz`. Test the sandbox purchase on that archive, not on the staging TestFlight build.
- The sandbox purchase from the demo is run once: Try the Demo → Apps → Towers → Relay → Subscribe (#3353), on a real iPhone with the Release archive above, followed by Delete Relay Account on the same card. The card needs the relay origin and App Attest, so a simulator or a build without the origin does not show it. Nobody has run this purchase or this deletion on the Release archive yet.

What the release contains, as the texts below describe it:

- **Two transports.** iCloud (free): the phone and the Mac exchange end-to-end encrypted records through the user's own CloudKit private database. Relay (auto-renewable monthly subscription, product `com.aiwatchtowers.watchtower.relay.monthly`): the same sealed records go through our relay server instead, delivered in under a second; one subscription per iPhone, up to 3 Macs.
- **AI chat** (Relay only). The phone sends the message to the user's own Mac (or headless host), sealed; the Mac runs the AI provider the user set up there (Claude, Codex, Ollama). The phone never talks to a model provider.
- **Photos.** Up to 4 images per chat message from the photo library, the camera, Files or paste, sealed before upload.
- **Artifacts.** HTML artifacts render in a sandboxed web view with no network access (no scheme loads, non-persistent store, no bridge); links inside the page are not followed; a link in a chat message or a page's Open button opens in the default browser.
- **Alerts.** Asks and stopped sessions reach the phone as pushes: through Relay, the push carries only the word "Watchtower" and a sealed body the phone opens itself.
- **Recording.** Meetings and voice notes recorded on the phone go to the Mac for transcription.
- **Account deletion** (#3349, guideline 5.1.1(v)). Apps → Towers → Relay card → Delete Relay Account erases the Relay account from the phone (relay `delete_account`, in production since relay efb046b). The Apple subscription is not touched: the confirmation and the result carry Manage Subscription.

## Listing (#178)

**Name** (≤ 30): `AIWatchtowers Remote` [20] (owner, ask #142).

**Subtitle** (≤ 30): `Your Mac's AI agents, in hand` [29]

**Category:** Productivity (primary), Developer Tools (secondary).

**Content Rights:** "No, it does not contain, show, or access third-party content": the app ships no third-party content; it shows only the user's own data, synced from their own Mac (ask #2962).

**Copyright:** `2026 <developer account name>` (the name on the Apple developer account).

**Promotional text** (≤ 170, editable without a new build) [161]:

> Answer your coding agents' questions, chat with the AI on your Mac and record meetings for it — away from the desk. Questions free over iCloud; chat needs Relay.

**Keywords** (≤ 100, comma-separated, no spaces) [92]: `claude,codex,agent,ai,assistant,workbench,companion,meeting,recorder,transcribe,kanban,board`

**Description** (≤ 4000):

> AIWatchtowers Remote is the iPhone companion to Watchtower for Mac. It puts the work your Mac runs in your pocket: the questions your AI agents are waiting on, the sessions they run, the boards they work, the chats you have with them and the meetings you record.
>
> REQUIRES WATCHTOWER FOR MAC
> The iPhone app shows what your own Mac publishes. Install Watchtower on your Mac from aiwatchtowers.com, open Settings → Mobile → Use Watchtower on iPhone, and scan the code with this app. Without a Mac you can still look around: tap Try the Demo on the first screen.
>
> ANSWER YOUR AGENTS
> When Claude Code or Codex needs a decision, a check or a document review, the ask reaches your phone. Answer it with a tap or a note, and the session on your Mac continues.
>
> FOLLOW AND START SESSIONS
> See which sessions are working, waiting or finished, read their reports, send a line into a running session, or start a task from the board.
>
> CHAT WITH THE AI ON YOUR MAC
> Ask the assistant you already use on your Mac — attach photos, read its answers and the pages it builds. The AI runs on your Mac, with your own provider; the phone only carries the conversation. Chat needs Relay.
>
> YOUR BOARDS
> Browse each workbench's targets and their status, comment, and move work along.
>
> RECORD MEETINGS
> Record a meeting or a voice note on the phone. Recording starts and stops only when you tap; the audio goes to your Mac, which transcribes it and writes the recap.
>
> FREE OVER ICLOUD, FASTER WITH RELAY
> The app is free and works through your own iCloud. The optional Relay subscription carries the same data through our relay server instead: changes arrive in under a second, alerts come as notifications, and chat works. One subscription covers this iPhone and up to 3 Macs.
>
> PRIVATE BY DESIGN
> Your content travels between your phone and your Mac end-to-end encrypted with keys only your devices hold — over iCloud and over Relay alike. Our relay server cannot read it. No analytics, no ads, no tracking.
>
> Relay is an auto-renewable monthly subscription. Payment is charged to your Apple ID at confirmation of purchase. The subscription renews automatically unless it is turned off at least 24 hours before the end of the current period; manage or cancel it in your App Store account settings. Terms of Use: https://www.apple.com/legal/internet-services/itunes/dev/stdeula/ · Privacy Policy: https://aiwatchtowers.com/privacy/

**Support URL:** `https://aiwatchtowers.com/` with the contact address `info@aiwatchtowers.com` (a `/support/` page can replace it later).
**Marketing URL:** `https://aiwatchtowers.com/`
**Privacy Policy URL:** `https://aiwatchtowers.com/privacy/`
**License Agreement (EULA):** Apple's standard licence (App Store Connect → App Information → License Agreement: keep "Apple's Standard License Agreement"). The paywall's **Terms** link opens the same text (`WT_TERMS_URL` in `WatchtowerMobile/Base.xcconfig`, #3350).

**Subscription metadata** (App Store Connect → Subscriptions → Relay): display name `Relay` [5]; description `Under-a-second sync, alerts and chat` [36 — limit 45]; review screenshot = the Relay screen (Apps → Towers → Relay) from the demo, taken on a real iPhone with the Release archive (the simulator does not show it); review note = the Relay paragraph of the App Review notes below.

## App Review notes (#182)

> AIWatchtowers Remote is the iPhone companion to Watchtower for Mac, a desktop app distributed outside the Mac App Store (Developer ID, aiwatchtowers.com). The phone shows what the user's own Mac publishes. There is no sign-up or login: the app asks for no email, password or name. Using Relay registers the phone under a pseudonymous account id the relay assigns (see the privacy policy).
>
> TO REVIEW WITHOUT A MAC: on the first screen tap "Try the Demo". It opens sample Macs with sample data: Inbox, Workbench (boards, sessions, asks), Chats and Apps (Towers, Calendar and recording, Settings). Answers, comments, chats and recordings in the demo stay on the device; a chat question gets a fixed sample answer. "Exit Demo" in the top bar returns to the first screen.
>
> LINKING A REAL MAC: the Mac shows a QR code under Settings → Mobile; the phone scans it and both devices exchange keys. A video of linking, live data, chat and the subscription: <link>.
>
> TRANSPORTS AND THE SUBSCRIPTION: by default the phone and the Mac exchange end-to-end encrypted records through the user's own iCloud (CloudKit private database) — free. "Relay" is an optional auto-renewable monthly subscription (Apps → Towers → Relay): the same sealed records go through our relay server instead, so changes arrive in under a second, alerts arrive as push notifications, and AI chat works. The relay cannot read content; it keeps a pseudonymous account id it assigns to the phone (also passed to StoreKit as the appAccountToken), the devices' public keys and App Attest key, the push token, the subscription's transaction id, status and dates, the continent the connection comes from, sizes, times and monthly traffic counts — the five App Privacy types. The subscription screen shows the price, Restore Purchases, and links to the Terms of Use (Apple's standard EULA) and the Privacy Policy. To test the purchase in the sandbox, without a Mac: Try the Demo → Apps → Towers → Relay → "Subscribe". It is the app's real purchase. Afterwards the screen says Relay is on; the sample Macs stay on iCloud and do not open, because Relay is chosen for each linked Mac.
>
> ACCOUNT DELETION (5.1.1(v)): in the app, no email or website. Apps → Towers → Relay card → "Delete Relay Account" → "Delete Account". The row shows whenever the phone has a Relay account, so in the demo it appears after the sandbox purchase above. Relay stops serving the account at once and erases it, the phone's keys and its push token shortly after; the card says "Relay account deleted.". The Apple subscription is not cancelled: the confirmation says so and offers "Manage Subscription" (Apple's subscription settings), as does the result.
>
> AI CHAT: the assistant runs on the user's own Mac with the provider the user configured there (Claude, Codex or a local model). The phone sends the message, sealed, through Relay to the Mac and shows the answer; it never contacts an AI provider and no AI runs on the phone or on our server. Photos and files the user attaches go the same way.
>
> WEB CONTENT: pages ("artifacts") the assistant builds render in a sandboxed WKWebView that loads nothing from the network. Links inside the page are not followed; a link in a chat message, or a page's Open button, opens in your default browser or the app that handles it. The app has no browser.
>
> BACKGROUND MODES: "audio" keeps a recording the user started running while the phone is locked; recording starts and stops only by the user's tap and shows the system recording indicator. "remote-notification" lets silent pushes (CloudKit's, or Relay's content-available push) refresh the data the Mac published.
>
> PERMISSIONS: the camera scans the Mac's QR code and takes photos the user sends in a chat; the photo library only for photos the user picks to attach; the microphone only for recordings the user starts; notifications for asks and finished sessions.

## Privacy policy — iPhone section (#177, #3352)

Published on `https://aiwatchtowers.com/privacy/` (repo `lending`, `public/privacy/index.html`, section `#iphone`). The Mac-only claims ("no servers", "we retain nothing", "no proxy of ours") are scoped to the Mac app there, and the iPhone section reads:

> **Watchtower for iPhone**
>
> The iPhone app is a companion to Watchtower for Mac. It talks to your Mac in one of two ways you choose for each Mac: through your own iCloud (free), or through Relay, our optional subscription server. Either way, what your phone and your Mac exchange is end-to-end encrypted with keys only your linked devices hold.
>
> - **iCloud, end to end encrypted.** Over iCloud, the phone and your Mac exchange data through your own iCloud account (Apple's CloudKit, your private database). Every record is encrypted on the device; Apple stores ciphertext, and we have no access to it.
> - **Relay, end to end encrypted.** Over Relay, the same encrypted records pass through our relay server, which cannot read them. Your phone registers with Relay when you tap Subscribe or Restore, or when you link, or try to link, a Mac that offers Relay, even if the phone keeps using iCloud. To deliver records it keeps: a pseudonymous account id our relay assigns to your phone when it first connects (not tied to your name or email; Apple receives it with your purchase, so your subscription finds your account); your devices' public keys, which Macs your phone is linked to, and the App Attest key Apple issues to the app; the phone's push token; your subscription's App Store transaction id, status and dates; the continent your connection comes from (to place your data); and sizes, times and monthly traffic counts. Your IP address is used to limit abuse and is not stored by our relay. Our hosting provider's operational logs, which may include your IP address and account id but never your content, are kept for a limited time.
> - **Retention on Relay.** Encrypted records addressed to a device are deleted 14 days after their last update, fetched or not. Records a Mac publishes are deleted 7 days after Relay's storage for that Mac finds no paid subscription linking it any more (it checks as subscriptions change); pairing records expire with their code. Your account id, this iPhone's keys and its push token are kept until you delete your Relay account (what stays after that, subscription records included, is below); backups of these records (never your content) are kept for up to 35 days, and our hosting provider's recovery history, which can include encrypted records, for up to 30 days.
> - **Deleting your Relay account.** In the iPhone app, tap Delete Relay Account on the Relay card (under Apps → Towers, or on the first screen while no Mac is linked) and confirm. The deletion is done once the card says “Relay account deleted.”; if the iPhone is offline, it finishes when Relay can be reached. Relay stops serving the account at once and erases this iPhone's keys, its App Attest key and its push token shortly after. Each Mac that uses Relay alone is unlinked from the phone and, when it can be reached, told; a Mac that this iPhone can also reach over iCloud stays linked over iCloud. Deleting does not cancel your subscription: cancel it in your App Store settings, or Apple keeps charging you. Your account record and the list of your linked Macs are normally kept for 7 days, so those Macs can still read what was already sent to them, then erased; messages waiting for them are normally erased within 14 days. Deletion records under your account's and phone's pseudonymous ids and our backups are normally kept for 35 days (longer only if a clean-up fails; every clean-up is retried until it succeeds), our hosting provider's logs, which include ids, for up to 14 days, and its recovery history for up to 30 days. Your App Store subscription record (Apple's transaction records and notifications, with the random purchase ids Relay gave Apple) is kept, linked to no existing account, so a subscription still paid for can be restored. Your Macs keep their own Relay registration. Random or pseudonymous ids with no key, content or contact in them can stay in other records, such as your Macs' last record of your account. If you cannot delete the account in the app, write to info@aiwatchtowers.com and we will delete what we can identify as yours.
> - **Subscriptions.** Purchases are made and billed by Apple. We receive the App Store's signed transaction records and notifications — never your payment details or your Apple ID.
> - **Notifications.** Alerts sent through Relay carry only the word "Watchtower" and an encrypted body that the phone opens itself; Apple and our relay see neither the title nor the text.
> - **AI chat.** The chat runs on your Mac with the AI provider you configured there. The phone sends your messages, photos and files, encrypted, through Relay to your Mac (or the host you run Watchtower on); no AI runs on our server, and we never see the conversation.
> - **On the phone.** What your Mac publishes (asks, sessions, boards, chats, calendar events, recaps) is kept in the app's own storage on the phone, protected by iOS Data Protection. Unlinking a Mac or deleting the app removes it.
> - **Camera, photos and microphone.** The camera scans the code your Mac shows when you link the phone, and takes photos you choose to send in a chat. Photos and files you attach are encrypted before they leave the phone. The microphone is used only for recordings you start and stop yourself; the audio is encrypted and sent to your Mac, which transcribes it, and the phone deletes its copy once the Mac has it.
> - **Pages and links.** Pages the assistant builds open in a sandboxed view that loads nothing from the internet and follows no links; a link in a chat message, or a page's Open button, opens in your default browser or the app that handles it.
> - **Service providers.** Relay runs on Cloudflare; its encrypted backups are stored with Backblaze. Apple delivers notifications, App Attest and purchases. None of them can read your content.
> - **No analytics or tracking.** The app has no analytics, crash-reporting or advertising SDKs, and we do not track you, sell your data, or share it for advertising. Relay's infrastructure providers process only the service data above and ciphertext.
> - **No AI training.** Your data is never used to train AI or machine-learning models — by us or, through us, by anyone else.

The rest of the page scopes its Mac-only claims: "the Mac app collects nothing", no proxy of ours for the Mac's provider calls, "without Relay we retain nothing from the Mac app", and a phone chat "travels encrypted through Relay to your Mac, and your Mac makes the request". Your rights gain unlinking, cancelling Relay, deleting the Relay account in the app, and asking for deletion by email when the app cannot.

**Account deletion (#3352, #3349):** done in the app and on the relay; the site's policy says so once lending's privacy PR is merged (Cloudflare deploys it on merge), which must happen before submission. Relay deletes an account with `delete_account` (relay efb046b, in production since 2026-12-24) and the phone's Relay card has Delete Relay Account (watchtower PR #1301). The policy names the button as the way to delete and keeps the email only as a fallback. What stays after a deletion, and for how long, follows the relay's account-deletion design (`docs/superpowers/specs/2026-12-20-account-deletion-design.md` in the relay repo, §7 item 3).

## App Privacy (#180)

Apple's definitions (App Privacy Details): data is *collected* when it leaves the device in a way that lets the developer or its partners access it longer than needed to serve the request in real time; *linked* is the default; *tracking* is linking with third-party data for advertising or sharing with data brokers. Data collected by Apple (purchases, APNs delivery) is not the developer's to disclose.

**Data collection: Yes.** All of the types below: **Linked to the user**, **not used for tracking**, purpose **App Functionality** only.

| ASC data type | What it is | Where |
|---|---|---|
| Identifiers → User ID | the relay account id (random UUID the relay assigns at registration; also the StoreKit `appAccountToken`) | relay AccountDO / DeviceDO |
| Identifiers → Device ID | the device id (hash of the phone's public key), the App Attest key id and public key, the APNs device token | relay DeviceDO |
| Purchases → Purchase History | the subscription's original transaction id, state, dates; the App Store's signed transactions and server notifications | relay SubscriptionDO / AccountDO |
| Location → Coarse Location | the continent of the connecting IP (Cloudflare's geolocation), stored to place the account's data | relay DeviceDO / AccountDO |
| Usage Data → Other Usage Data | monthly traffic and mailbox byte counts per phone, for the fair-use limit | relay DeviceDO |

**Not collected** (with the reason):

- **User content** (asks, answers, chat messages, photos, files, audio, boards): sealed on the device with keys only the user's devices hold (CryptoKit, see export-compliance.md); the relay and Apple store ciphertext they cannot read, so neither we nor a partner can access it. iCloud records sit in the user's own CloudKit private database.
- **IP address:** used in real time as a rate-limit key and not stored by the relay; the hosting provider's operational logs keep it for a limited time, for running the service only (the policy says so). App Store Connect has no IP-address type; Apple counts IP-derived location as Coarse Location, which is declared above.
- **Diagnostics:** the app has no crash or analytics SDK; MetricKit's daily reports stay on the phone (battery diagnostics screen).
- **Payment info, email, name, contacts:** never seen; purchases are Apple's.

The app's privacy manifest (`WatchtowerMobile/Sources/PrivacyInfo.xcprivacy`) lists the same five types (`NSPrivacyCollectedDataType…`, linked, not tracking, `NSPrivacyCollectedDataTypePurposeAppFunctionality`). The Notify Service extension's manifest keeps `NSPrivacyCollectedDataTypes` empty: it only opens a sealed alert on the phone and links no relay code.

## Age Rating (#180)

Apple's questionnaire (2025–2026 version: 4+/9+/13+/16+/18+) has no separate AI question; Apple asks to weigh "AI assistants and chatbot functionality" into the content answers. The chat is the user's own assistant on their own Mac, which can write arbitrary text, so the honest content answers are **Infrequent**, not None:

| Section | Answer |
|---|---|
| In-App Controls: Parental Controls / Age Assurance | No / No |
| Capabilities: Unrestricted Web Access | **No** — the artifact view loads nothing from the network; links open in the default browser, outside the app |
| Capabilities: User-Generated Content | No — nothing is shared with other users |
| Capabilities: Social Media / Messaging and Chat | No / No — chat is with the user's own AI, not with other people |
| Capabilities: Social Media Disabled for Users Under 13 | **No** — a mandatory question even when Social Media is No; Yes would claim that the app has social features and calls the Declared Age Range API, and it does neither |
| Capabilities: Shared Location / Advertising | No / No |
| Mature Themes: Profanity or Crude Humor | **Infrequent** |
| Mature Themes: Horror or Fear Themes | None |
| Mature Themes: Alcohol, Tobacco or Drug Use | None |
| Mature Themes: Dating and Relationships | No (a No/Yes question) |
| Medical or Wellness: Medical or Treatment Information | **Infrequent** |
| Medical or Wellness: Health or Wellness Topics | **Yes** (a No/Yes question, no Infrequent) — the user's AI chat can answer a question about health just as it can one about treatment; the app itself offers no such content |
| Sexuality or Nudity, Violence (all items) | None |
| Chance-Based Activities (all items) | None / No |
| Additional Information: Age Categories and Override | Not Applicable — the licence is Apple's standard EULA, with no age minimum of ours |
| Additional Information: Age Suitability URL (optional) | empty |

**Result: 13+.** Answering every item None would give 4+, which an AI assistant that can answer anything would not honestly earn; 13+ also matches general-purpose AI chat apps. Guideline 5.1.2(i) (sharing personal data with a third-party AI): a chat written on the phone travels sealed to the user's own Mac, which sends it to the AI provider the user set up there, under the user's own provider account; neither the app nor our server sends anything to an AI provider. The privacy policy states this flow ("AI chat" and "AI and your data"), and the user chose and connected the provider on the Mac.

## Price, availability, release (#180)

- **Price:** the app is free; Relay is an auto-renewable subscription (Paid Apps Agreement signed, product created — ask #2812).
- **Availability:** 174 countries and regions, the EU included: the DSA trader status is declared (ask #2812). China mainland is excluded: App Store Connect asks for a Security Assessment and an AI-generated content (AIGC) services declaration there, and neither is filed (ask #2961).
- **Release:** manual after approval (ask #142).
- **Version:** the number on the version page is the app's real version (0.35.1 now), never 1.0. It must equal the `MARKETING_VERSION` of the attached build, which `make mobile-archive` takes from the Mac's version, so change it on the page when a newer build is submitted.
- **Apple silicon Macs and Apple Vision Pro:** both off (on by default). On a Mac the iPhone app would appear in the Mac App Store, while the real Mac app is distributed outside it (ask #2961).

## Screenshots (#179)

6.9" (1320 × 2868), in [screenshots-6.9/](screenshots-6.9/), in upload order. Taken from the demo with `make mobile-shots SIM="iPhone 17 Pro Max" MOBILE_DEST='platform=iOS Simulator,name=iPhone 17 Pro Max,OS=26.4'` (`ScreenshotTourTests`; one simulator of that name, on iOS 26.4). The tour writes `<frame>-light.png` and `-dark.png` to `build/mobile-shots/`; each file below is the light frame from the "Tour frame" column, renamed, with its alpha channel flattened onto white (App Store Connect refuses PNGs with an alpha channel). Sample data only (`DemoSeed`). The frames are rendered views, not device screenshots: no status bar, and the glass tab bar on `1-inbox.png` shows the row under it as blurred text.

| # | File | Screen | Tour frame |
|---|---|---|---|
| 1 | `1-inbox.png` | Inbox: questions waiting, working sessions, the next meeting | `01-now` |
| 2 | `2-session.png` | A workbench session with its asks inline | `09-session-11-waiting` |
| 3 | `3-ask-answer.png` | An answered check ask, ready to send | `15b-ask-111-check-marked` |
| 4 | `4-board.png` | The workbench board | `06-workbench-board` |
| 5 | `5-chat.png` | A chat with two actions waiting for approval | `C2c-chat-approvals` |
| 6 | `6-calendar.png` | Calendar with a recording being transcribed | `03-calendar` |

No Relay screen: its card needs the relay origin and App Attest, which a simulator does not have, so the set does not show it.
