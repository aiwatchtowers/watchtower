# Watchtower for iPhone — export compliance (encryption)

Board #3351. The answers App Store Connect asks about encryption for the iPhone app (and its two extensions), the reasoning behind them, and what keeps `WatchtowerMobile/Info.plist` in step. Re-check this page whenever the phone links a new library or a new kind of cryptography.

## What the app encrypts, and with what

| Use | Algorithms | Provided by |
|---|---|---|
| HTTPS and the relay WebSocket (`RelayHTTP`, `RelaySocket`) | TLS | `URLSession` (iOS) |
| iCloud sync | TLS, CloudKit | iOS |
| End-to-end sealing of records, attachments, recordings and alert pushes between the phone and the user's own Mac; relay device identity | ChaChaPoly (AEAD), Curve25519 (key agreement, signatures), HKDF, HMAC, SHA-256 | **CryptoKit** (iOS) |
| App Attest | ECDSA, by the Secure Enclave | DeviceCheck (iOS) |
| SQLCipher, linked through the GRDB fork (the phone opens its databases without a key today and relies on iOS Data Protection; the classification is the same either way) | AES-256, HMAC-SHA512, PBKDF2 | **SQLCipher**, built against **CommonCrypto** (iOS) |
| Keys at rest | — | Keychain (iOS) |

The SQLCipher check: the `SQLCipher.xcframework` the phone links (Zetetic's `SQLCipher.swift`, through our GRDB fork, see `WatchtowerKit/Package.swift`) imports only `CCCryptor*`, `CCHmac*`, `CCKeyDerivationPBKDF` and `SecRandomCopyBytes` and names its provider `commoncrypto`; it carries no OpenSSL or libtomcrypt code. Verify with:

```sh
nm -u <DerivedData>/SourcePackages/artifacts/sqlcipher.swift/SQLCipher/SQLCipher.xcframework/ios-arm64/SQLCipher.framework/SQLCipher | grep -E 'CC|EVP_|SecRandom'
```

The phone's other packages (GRDB, swift-markdown/cmark, swift-protobuf) contain no cryptography. No proprietary or non-standard algorithm is used anywhere: every primitive is an internationally standardised one, and every implementation is the operating system's.

## Apple's questions and our answers

Apple's rule (*Complying with encryption export regulations*): `ITSAppUsesNonExemptEncryption` is NO when the app "only uses forms of encryption that are exempt from export compliance documentation requirements", and "the use of encryption that's built into the operating system … is exempt from export documentation upload requirements, whereas the use of proprietary encryption is not." Apple's documentation table: encryption limited to what is in Apple's OS needs no documentation; a standard algorithm not provided by the OS needs the French declaration (only for distribution in France); a proprietary algorithm needs a CCATS and the French declaration.

| App Store Connect question | Answer |
|---|---|
| Does your app use encryption? | **Yes** |
| Which type of encryption algorithms does your app implement? (proprietary / standard instead of or in addition to the OS's / both / none of the above) | **None of the algorithms mentioned above** — only encryption within Apple's operating system (URLSession TLS, CryptoKit, CommonCrypto via SQLCipher, Keychain) |
| French encryption declaration | Not asked for this answer; nothing to upload |

`Info.plist`: `ITSAppUsesNonExemptEncryption` = **NO**, no `ITSEncryptionExportComplianceCode` (Apple issues a code only after approving uploaded documents). With the key in the plist, App Store Connect does not ask on each upload.

## The EAR classification behind it

The app is exported from the United States by the App Store, so the US Export Administration Regulations apply whatever the developer's country.

- It is not outside Category 5 Part 2: the encryption protects the confidentiality of user content, so neither the authentication-only carve-out nor the "primary function is not information security" note fits cleanly (an app built around encrypted sync and storage is the information-security case).
- It qualifies as **mass market** (Note 3 to Category 5 Part 2): sold to the public through the App Store, not user-modifiable, standard algorithms, installable by the user without vendor support. That makes it **5D992.c**, self-classified under **§ 740.17(b)(1)**.
- Since the BIS rule of 29 March 2021 (86 FR 16482), a mass-market end-user item self-classified under § 740.17(b)(1) needs **neither a classification request (CCATS) nor the annual self-classification report**; the report remains only for mass-market components, chips, chipsets and their executable software, which this app is not.
- France: the declaration is needed only for a standard algorithm the app ships outside the OS. It ships none, so the app is available in France with no ANSSI filing.

Conclusion: **exempt in Apple's sense, mass market 5D992.c in the EAR's; no CCATS, no annual report, no upload.**

## When to revisit

The answer turns to "standard algorithms in addition to the OS" (`ITSAppUsesNonExemptEncryption` = YES, French declaration or France removed) if the phone ever links a cryptographic library of its own: a SQLCipher build on OpenSSL or libtomcrypt, libsodium, swift-crypto's BoringSSL on iOS, an own cipher implementation. A proprietary algorithm would add a CCATS.

Sources: developer.apple.com/documentation/security/complying-with-encryption-export-regulations; App Store Connect Help, "Export compliance documentation for encryption" and "Overview of export compliance"; BIS, Encryption controls (bis.gov); 15 CFR 740.17; Federal Register 2021-05481; zetetic.net/sqlcipher/export-compliance.
