# iPhone: images

On the Watchtower iPhone app, you can give a Workbench session or a new target up to four images: pasted, from your library or from the camera. It needs a linked phone (see [iPhone](iphone.md)).

## Why use it

You spot a broken screen away from your desk. Take a screenshot, paste it into the session's chat, and the agent looks at it.

## How it works

Each image goes to your tower as soon as you add it, so the tower must be awake. A thumbnail spins until the image has arrived, and you can send once all of them have.

The agent gets the images as files on your tower. They stay there for 7 days; images on a target stay with the target. Watchtower makes a large photo smaller first (the limit is 5 MB).

## Using it

### Send images to a session
<!-- learn
id: iphone-images-session
title: Send a screenshot from your iPhone
text: Copy an image, hold the field in a session's chat on the phone and tap **Paste**; the agent gets the file.
area: iphone
level: next
kind: feature
since: 0.31.0
-->

1. Open the session's chat.
2. Touch and hold **Message the session…** and tap **Paste**, or tap **+** and choose **Photo Library** or **Camera**.
3. Add text if you want, then send. Images can go without text.

**✕** on a thumbnail removes it. Your line and its images stay in the field until the tower takes them, and you can't send another line until then. Writing needs typing allowed; see [Let the phone do more](iphone.md#let-the-phone-do-more).

### Start a session with images
<!-- learn: none -->

In **New session**, paste into the task or brief, or use the photo and camera buttons under it. With **No target**, images alone are enough to start. The buttons show only when the Mac allows this phone to type.

The images stay until you close the sheet, so **Start a new one** sends them again.

### Add images to a new target
<!-- learn: none -->

On the **Board**, tap **+** and add images under **Intent (optional)**, then tap **Add the target**. The sheet stays open until your tower has added it. **Close** hides the sheet but does not take the target back.

## When it's empty or wrong

- **A red "!" on a thumbnail**: the image did not arrive. Tap it for **Retry** or **Remove**. If it fails again after about two minutes, wake the tower or update Watchtower there.
- **Paste puts in text, not the image**: the copied item holds both, and text wins. Save the image and add it from **Photo Library**.
- **"Up to 4 images"**: the field is full. Send these four, or remove one to add another.
- **"An image has not reached your Mac yet. Send it again."**: your text and images are still in the field; send again.
- **"An image is no longer on your Mac. Attach it again."**: it is over 7 days old. Remove it and add it again.
- **"Some photos didn't load"**: the phone could not get them, for example from iCloud with no network. Add them again.
- **The images are gone from the field**: you switched to another tower. Leaving a chat and coming back keeps them, as does folding or unfolding the phone. A line you already sent still goes with its images. Add them again only if you had not sent it, or the tower refused it.

## Related

- [iPhone: the workchat](iphone-workbench.md)
- [iPhone: AI chat](iphone-chat.md)

For developers: [docs/features/mobile-companion.md](../../features/mobile-companion.md)
