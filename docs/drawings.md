# Drawings

A drawing is an `.excalidraw` file in the Drive, and opens in **Superit Whiteboard**: [Excalidraw](https://excalidraw.com),
served by the Drive itself. It needs no other server, and nothing to be set up. `DRIVE_DRAWINGS=off` (see
[Settings](settings.md)) switches it off: "Drawing" is then not in New, and the files download like any other.

## Using it

**New → Drawing** makes a drawing in the folder that is open, and opens it. A file's name opens it again, for whoever may
edit it to draw, and for whoever may view it to look. Several people can have the same drawing open, and what each draws
appears for the others.

There is no button to save. The Drive saves the file ten seconds after the last change, at least once a minute while
people go on drawing, and when the last person leaves. The bar above the drawing says whether it is saved. When it could
not be, it says why, the Drive goes on trying, and the page asks before it is closed. Without a connection drawing goes
on in the page, and is sent once there is one.

Images can be pasted, dropped or inserted, and are kept in the file. The menu saves the drawing as a PNG, an SVG or an
`.excalidraw` file. That file is Excalidraw's own: it opens on excalidraw.com and in every other program that opens such
files, and theirs open here.

Not here, though Excalidraw has it: its library, live rooms and share links (sharing is the Drive's), other websites shown
inside a drawing, diagrams made from Mermaid or by AI, and opening another drawing over the one that is open. A file that
has elements of these keeps them. Chinese, Japanese and Korean texts are in the browser's own font.

Guests, and people with a public link, cannot open drawings in the browser yet: they download them.

## Limits

| | |
|---|---|
| A file | 64 MiB, images and all |
| What is drawn in one, without its images | 6 MiB and 20,000 elements |
| An image | 8 MiB as it is in the file: about 6 MB |
| Drawings open at once | 32, while what is drawn in all of them is below 12 MiB |
| Images of open drawings, on the Drive's disk | 512 MiB |

A drawing that is larger, or a file that is damaged, does not open and says so, and can still be downloaded. What does not
fit any more into an open drawing is not taken, and its page says so.

What is drawn is held in memory while a drawing is open, and its images are in the data folder (`drawings/`, emptied when
the Drive starts). In a container of 64 MiB the Drive was seen to use some 20 MiB with a drawing of 60 MB of images open,
and 47 MiB with 9 MB of elements in two drawings, the most it takes.

## How it works

**One writer.** While somebody has a drawing open, a room in the Drive (`internal/drawings`) holds it, and only the room
writes the file. A browser joins the room over a WebSocket, sends the elements that changed, whole, and gets those that
others changed. Of two copies of an element the one with the higher `version` stands, and of the same version the one with
the lower `versionNonce`: Excalidraw's own rule, so every browser and the room come to the same drawing. The room keeps
every field it does not know, and so does the file.

**Who may.** The Drive decides on each person when they join, again when anybody's access changes, and again each time the
file is read or saved, as with any request (see [Editors](development.md#editors)). A viewer's changes are not taken,
whatever their browser sends. The room saves as somebody who may still change the file, the last who did first.

**A file that is not the room's any more.** Before each save the storage is asked whether the file is still the one the
room wrote last. When something else has written it, the room does not write over it: it closes the drawing, and each page
says so and offers what it has as a download.

**When the Drive stops,** it saves the open drawings within seven seconds and tells their pages, which come back by
themselves. When it is killed, each page that is still open sends what the file does not have.

**What the page may do.** Its `Content-Security-Policy` allows the Drive's own files, the drawing's images, which are in
the page (`data:` and `blob:`), and the WebSocket. It reaches no other host, shows no other page inside it, and runs no
script but the interface's. A drawing's links open in a new tab, web and mail addresses only.

**Excalidraw** is its published package, `@excalidraw/excalidraw`, changed a little as the interface is built. What is
changed, and why, is at the top of `web/vite-excalidraw.ts`, and the build fails when a new version no longer has what is
changed. To move to another version, change `web/package.json`, build, run `make notices`, look at what its words lack in
Hungarian (`bun test` says), and try the page in a browser.
