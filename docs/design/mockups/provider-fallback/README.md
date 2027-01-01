# Provider fallback: pictures

The states of the provider fallback panels in Settings and in the chat. **Spec:** [provider-fallback-design](../../../superpowers/specs/2026-11-02-provider-fallback-design.md).

The data is made up, and 14:30 is the fixture's time. The scenes are registered in `DesignShotCatalog` through `ProviderFallbackShotFixtures.shots`. Texts and states are in `ProviderFallbackPreview`, its tests in `ProviderFallbackPreviewTests`.

To render them again: `make desktop-shots DESKTOP_SHOTS=docs/design/mockups/provider-fallback`. It renders the whole catalog; only the `provider-fallback-*` files belong here.

## Narrow panels

Settings, both quotas used up. It promises that the source data is kept, not that every job is repeated.

![Settings light](provider-fallback-bothLimited-narrow-light.png)
![Settings dark](provider-fallback-bothLimited-narrow-dark.png)

The chat, when the limit comes after the turn began. The turn stops; the button opens the actions and does not repeat the prompt.

![Chat light](provider-fallback-stopped-narrow-light.png)
![Chat dark](provider-fallback-stopped-narrow-dark.png)

## Recovery

Background work returns to the preferred provider. The current chat stays on the reserve until the owner changes it.

![Recovery](provider-fallback-recovered-codex-light.png)

## All states

| Scene | Light | Dark |
|---|---|---|
| `applyError` | [Light](provider-fallback-applyError-light.png) | [Dark](provider-fallback-applyError-dark.png) |
| `applying` | [Light](provider-fallback-applying-light.png) | [Dark](provider-fallback-applying-dark.png) |
| `bothLimited` | [Light](provider-fallback-bothLimited-light.png) | [Dark](provider-fallback-bothLimited-dark.png) |
| `bothLimited-narrow` | [Light](provider-fallback-bothLimited-narrow-light.png) | [Dark](provider-fallback-bothLimited-narrow-dark.png) |
| `checking` | [Light](provider-fallback-checking-light.png) | [Dark](provider-fallback-checking-dark.png) |
| `connectionError` | [Light](provider-fallback-connectionError-light.png) | [Dark](provider-fallback-connectionError-dark.png) |
| `connectionNetworkError` | [Light](provider-fallback-connectionNetworkError-light.png) | [Dark](provider-fallback-connectionNetworkError-dark.png) |
| `empty` | [Light](provider-fallback-empty-light.png) | [Dark](provider-fallback-empty-dark.png) |
| `fallback-codex` | [Light](provider-fallback-fallback-codex-light.png) | [Dark](provider-fallback-fallback-codex-dark.png) |
| `fallback` | [Light](provider-fallback-fallback-light.png) | [Dark](provider-fallback-fallback-dark.png) |
| `notInstalled` | [Light](provider-fallback-notInstalled-light.png) | [Dark](provider-fallback-notInstalled-dark.png) |
| `notVerified` | [Light](provider-fallback-notVerified-light.png) | [Dark](provider-fallback-notVerified-dark.png) |
| `pinned` | [Light](provider-fallback-pinned-light.png) | [Dark](provider-fallback-pinned-dark.png) |
| `policy` | [Light](provider-fallback-policy-light.png) | [Dark](provider-fallback-policy-dark.png) |
| `probing` | [Light](provider-fallback-probing-light.png) | [Dark](provider-fallback-probing-dark.png) |
| `ready-codex` | [Light](provider-fallback-ready-codex-light.png) | [Dark](provider-fallback-ready-codex-dark.png) |
| `ready` | [Light](provider-fallback-ready-light.png) | [Dark](provider-fallback-ready-dark.png) |
| `recovered-codex` | [Light](provider-fallback-recovered-codex-light.png) | [Dark](provider-fallback-recovered-codex-dark.png) |
| `recovered` | [Light](provider-fallback-recovered-light.png) | [Dark](provider-fallback-recovered-dark.png) |
| `stopped` | [Light](provider-fallback-stopped-light.png) | [Dark](provider-fallback-stopped-dark.png) |
| `stopped-narrow` | [Light](provider-fallback-stopped-narrow-light.png) | [Dark](provider-fallback-stopped-narrow-dark.png) |
| `unsupported` | [Light](provider-fallback-unsupported-light.png) | [Dark](provider-fallback-unsupported-dark.png) |
