# Give the always-on host an AI key

Relay isn't in the current version of Watchtower for iPhone, and an always-on host works only over Relay.

Your always-on host runs its own AI: the Mac's Claude or Codex sign-in stays on the Mac. This page gives the host an API key, or signs its Claude Code or Codex in, from a terminal on the host. Set the host up first: [Set up an always-on host on a Raspberry Pi](always-on-host.md).

## Why use it
<!-- learn: none -->

The host writes your briefing and runs your automations while the Mac is away, and every one of those runs calls a model. An API key from your Claude Console organization keeps them going on its own: some plans include monthly API credits that such a key spends.

## How it works
<!-- learn: none -->

Give the host the provider your Mac's Watchtower uses, Claude or Codex: the host takes the provider and its models from the Mac's settings, so you only give it the key or the sign-in. You do both ways in the host's own terminal. Nothing of the key or the sign-in passes through the Mac, the phone or the relay.

- **API key (recommended for background work).** `watchtower aoh llm set-key` stores the key in a file only you can read. From the next run on, every AI run of that provider on the host uses the key instead of a sign-in: the daemon's, the chat's and the command line's. The key never goes into a log.
- **Sign-in with your plan.** You sign Claude Code or Codex in on the host, as on the Mac. Background work on a plan login may be moved to usage credits or stopped by the provider; an API key from your Console organization always works.

Automation recipes' `agent()` runs are the exception: their environment never carries an API key, so they always use the sign-in. A host with only a key runs those recipes only after you also sign Claude Code or Codex in on it.

Either way, the host runs no background AI (the briefing, automations) until you allow it there with `watchtower ai background allow`.

## Using it
<!-- learn: none -->

### Store an API key
<!-- learn
id: always-on-host-ai-key
title: Give the always-on host its own AI key
text: Run `watchtower aoh llm set-key` on the host, so its AI runs while the Mac is away without a plan sign-in.
area: setup
level: power
kind: tip
since: 0.34.0
-->

1. Create an API key in your Claude Console organization (or your OpenAI platform account, for Codex).
2. On the host, run `watchtower aoh llm set-key --provider claude` (or `--provider codex`).
3. Paste the key at **API key (not shown):** and press Return. Piping it in works too: `watchtower aoh llm set-key --provider claude < key.txt`.
4. It prints **Stored the claude API key in <path> (mode 0600).** and **The next AI run uses it.**

To go back to the sign-in, delete that file. To change the key, run `set-key` again.

### Sign in with your plan

1. On the host, run `claude` and sign in. With no browser on the host, it prints a URL: open it on another device and follow its steps.
2. For Codex, run `codex login --device-auth` and follow its steps.

## When it's empty or wrong
<!-- learn: none -->

- **`set-key` says "this provider takes no API key".** Only `claude` and `codex` take a key. Check the `--provider` value.
- **The key is stored, but runs still use the sign-in.** A run skips a key file it cannot use: one other users can read, an unreadable one or a malformed one. Run `chmod 600` on the file `set-key` printed, or run `set-key` again; the next run picks it up.
- **Automations that call `agent()` fail on a host with only a key.** Their runs never get the key. On the host, run `claude` (or `codex login --device-auth`) and sign in.
- **The host stops making AI calls after a while on a plan login.** The provider moved background work off your plan or stopped it. Store an API key.
- **No background AI runs at all.** `watchtower ai background status` does not say **Background AI: allowed**. Run `watchtower ai background allow` on the host.

## Related

- [Set up an always-on host on a Raspberry Pi](always-on-host.md)
- [Sign an account in on the always-on host](always-on-host-sign-in.md)
- [AI providers, models and cost](../concepts/ai-providers-and-cost.md)

For developers: [docs/features/always-on-hub.md](../../features/always-on-hub.md)
