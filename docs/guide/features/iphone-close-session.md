# iPhone: close a session

On the Watchtower iPhone app, you can close a Workbench session you no longer need: its agent stops, its worktree and branch go, and the session leaves both devices. It needs a linked phone (see [iPhone](iphone.md)).

## Why use it

You are away from your desk and a finished session still holds a worktree. Close it from the phone and the disk space comes back.

## How it works

Your tower does the work, so it must be awake. It stops the agent if it works, then runs the same cleanup as deleting a session on the Mac. It removes a worktree or branch only when the session owns it (made for it or handed to it), nothing unsaved is in it, and its commits are merged or pushed. A worktree the session does not own stays on disk.

If something is left, the tower keeps it and the session stays, as an ordinary finished session on both devices.

## Using it

### Close a session
<!-- learn
id: iphone-close-session
title: Close a session from your iPhone
text: **⋯** → **Close Session…**; its worktree and branch go once nothing is unsaved and its commits are merged or pushed.
area: iphone
level: next
kind: feature
since: 0.32.0
-->

1. Open the session, tap **⋯** and choose **Close Session…**. Or hold the session in a workbench's list.
2. Confirm. A working session asks "The agent is working. Stop it and close this session?" and the button is **Stop and Close**.
3. The feed shows **Closing on your tower…**, or **Waiting for your tower…** while the tower is away. When it is done, **Session closed** appears with a summary.

It needs **Type into sessions from this phone**, and the phone allowed to type on the Mac; see [Let the phone do more](iphone.md#let-the-phone-do-more).

## When it's empty or wrong

- **Not closed: work was kept**: the card lists each kept item and why. Commit or push the work and close the session again, or clean it up on your tower (**Clean Up…** on the Mac).
- **Close Session… is missing**: first look in the feed for **Close · Sending…**, **Close · Waiting for your tower…** or **Close · Closing on your tower…**; it hides while an earlier close is pending. Otherwise the phone may not type into sessions yet. Turn on **Type into sessions from this phone** and allow typing for this phone on the Mac.
- **Update Watchtower on your tower to close sessions from here.**: your tower runs an older Watchtower. The item stays, and the close is refused after you confirm. Update Watchtower on the Mac and try again.
- **The tower stopped during the close. Check the session on your tower.**: the close may not have started or may be done. Check the session on the Mac. If it is still hidden, restart Watchtower on the Mac; it finishes the cleanup when it starts or when its background service reconnects. That is the Mac's own delete, which can remove the session while unsaved or unpushed work stays on disk. If it cannot finish, the session shows there as **Not fully cleaned**.
- **The agent did not stop. Nothing was closed.**: try again, or stop it on the Mac.
- **The agent started working again. Nothing was closed.**: the agent started after you confirmed. Close it again; this time the phone asks to stop it first.

## Related

- [iPhone: the workchat](iphone-workbench.md)
- [iPhone: permission prompts and interrupts](iphone-agent-prompts.md)
