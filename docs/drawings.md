# Drawings

A drawing is an `.excalidraw` file in the Drive, and opens in **Superit Whiteboard**: [Excalidraw](https://excalidraw.com),
served by the Drive itself. It needs no other server, and nothing to be set up. `DRIVE_DRAWINGS=off` (see
[Settings](settings.md)) switches it off: "Drawing" is then not in New, and the files download like any other.

## Using it

**New → Drawing** makes a drawing in the folder that is open, and opens it. A file's name opens it again, for whoever may
edit it to draw, and for whoever may view it to look.

Several people can draw in the same drawing at once. What each draws appears for the others, and so do their cursors, with
their names, and what they have selected; the bar above the drawing shows who else is there. Undo takes back what one did
oneself. Someone is called what the Drive's member list calls them. Whoever has no name there, or has an email address for
one, has a made-up name, such as "Alpine Wanderer", always the same one: nobody's email address is told.

**To follow somebody,** click their initial in the bar; on a phone, or when there are many, the list that opens. The page
then shows all of what they see, as they move and zoom, and says whose view it is. It ends with another click, or as soon
as one moves, zooms or clicks the drawing oneself. When they are gone for less than ten seconds, as when a connection is
lost, it goes on. Of two people who follow each other only the last one to ask does.

There is no button to save. The Drive saves the file ten seconds after the last change, at least once a minute while
people go on drawing, and when the last person leaves. The bar above the drawing says whether it is saved. When it could
not be, it says why, the Drive goes on trying, and the page asks before it is closed. Without a connection drawing goes
on in the page, and is sent once there is one. What others deleted meanwhile is then gone here too, unless it was changed
here since.

Images can be pasted, dropped or inserted, and are kept in the file. The menu saves the drawing as a PNG, an SVG or an
`.excalidraw` file. That file is Excalidraw's own: it opens on excalidraw.com and in every other program that opens such
files, and theirs open here.

Not here, though Excalidraw has it: its library, live rooms and share links (sharing is the Drive's), other websites shown
inside a drawing, diagrams made from Mermaid or by AI, and opening another drawing over the one that is open. A file that
has elements of these keeps them. Chinese, Japanese and Korean texts are in the browser's own font.

**A file that something else replaces** while it is open, such as an upload over it, a sync or an older snapshot, is not
written over. What was drawn is saved beside it as `Plan (conflict 2026-01-31 15:04).excalidraw`, the page says so, and
**Open again** shows the file as it is now.

### Guests and people with a public link

A guest draws in the drawings that were shared with them as editor, together with everybody else, and makes new ones
where they may upload. As a viewer they watch. Whoever has a public link watches, whatever the page sends. An upload-only
link opens nothing. Those who watch see where the others point and can follow them, but nobody sees where they point, and
they cannot be followed. (A member who may only view points like everyone else.) They get to a drawing with **Open** or **Edit in the browser** on their own pages, on the Drive's own
address, and `DRIVE_OUTSIDE_EDITORS=off` (see [Settings](settings.md)) leaves them only the download.

To the others a guest is a made-up name and "(guest)", always the same one, and a visitor a made-up name and "(visitor)"
for as long as they have the page open. When the link or the guest is removed, the end date comes, or sharing outside the
project is switched off, the drawing closes for them at once. Opening a drawing counts as one use of the link.

### Bringing drawings from Excalidraw

In Excalidraw, on excalidraw.com or on a server of your own, open the drawing and choose **Save to…** in its menu, then
**Save to file**. That makes an `.excalidraw` file with the images in it. Upload it into the Drive like any other file, and
open it there. A drawing with a live room or a share link in Excalidraw is saved in the same way: the link goes on
showing the old one, so share the file in the Drive instead. Libraries stay in the browser that has them.

## Limits

| | |
|---|---|
| A file | 64 MiB, images and all |
| What is drawn in one, without its images | 6 MiB and 20,000 elements |
| An image | 8 MiB as it is in the file: about 6 MB |
| Drawings open at once | 16, in 50 windows, while what is drawn in all of them is below 8 MiB |
| Images of open drawings, on the Drive's disk | 512 MiB |

Guests and visitors may take half of what all drawings may, so that members can always open some: 8 drawings, with 4 MiB
drawn in them and 256 MiB of images, in 25 windows, of which 5 for one guest and 15 through one link. A drawing that a
member has open too counts among those while an outsider is in it. A member who draws in it may go beyond the half, an outsider not.
A drawing with more than 4 MiB in it does not open for outsiders. Whoever is one too many is told so and let in when there
is a place. These limits are apart from those of Superit Office.

A drawing that is larger, or a file that is damaged, does not open and says so, and can still be downloaded. What does not
fit any more into an open drawing is not taken, and its page says so.

What is drawn is held in memory while a drawing is open, and its images are in the data folder (`drawings/images/`, emptied when
the Drive starts). In a container of 64 MiB the Drive was seen to use some 20 MiB with a drawing of 60 MB of images open.
`make test-memory` opens as many drawings as it takes, in as many windows and with as much in them. A third of the people
draw all the time, all of them point around, one in eight is on a slow line, and images are put in. The Drive then used
33 to 35 MiB. With 40 downloads and 10 uploads of 256 MiB meanwhile it was at the container's 64 MiB, of which 25 to 27
MiB its own memory, 15 to 28 MiB network buffers and the rest page cache, which the kernel takes back. Nobody was cut off,
and a change was taken within 0.7 seconds at most. For that, 24 transfers are in flight at once instead of 32 while a drawing
is open (see [Operations](operations.md#large-transfers-and-the-memory-figure)). The same test has five outsiders in
Superit Office too, the most there may be, played by a stand-in that sends without a pause: they add 8 to 10 MiB, half of
it network buffers. All together, about 60 MiB cannot be taken back (25 to 26 MiB the Drive's own, 29 to 32 MiB network
buffers, 2 MiB the kernel's), whether the container may have 64 MiB or 96. So it fits into 64 MiB, with little to
spare. Twice as many drawings and windows, with 12
MiB in them and 32 transfers, needed 73 MiB without the page cache.

## How it works

**One writer.** While somebody has a drawing open, a room in the Drive (`internal/drawings`) holds it, and only the room
writes the file. A browser joins the room over a WebSocket, sends the elements that changed, whole, and gets those that
others changed. Of two copies of an element the one with the higher `version` stands, and of the same version the one with
the lower `versionNonce`: Excalidraw's own rule, so every browser and the room come to the same drawing. The room keeps
every field it does not know, and so does the file.

**The order** of the elements is in their `index`, which each browser makes for what it puts in: two that put something in
at the same place make the same one. The room gives the one that came later the next free place, and tells everyone, so it
is the same everywhere. Excalidraw would have each browser do that for itself, with a result of its own.

**What was deleted.** An `.excalidraw` file holds what is there, not what was deleted, and stays that way: other programs
open it. The room remembers what was deleted for an hour at least, and for as long as it is open while there is space.
For whoever comes back after that, their own page knows: it keeps the versions of what the file held at the last save it
was told of. What is in the page just as it was in the file, and not in the drawing any more, was deleted by somebody, and
goes. What was changed or made here since, or was never told to be saved, is sent again.

**Slow connections.** The Drive sends a page the next changes when the page has taken the last ones, and then each element
only as it is by then, so a slow line gets fewer steps, not a growing delay. Cursors go the same way, and so does what
somebody sees who is followed. They are not in the file, and each tells only a number of this room, where it points and
what is selected.

**Each cursor goes to everybody,** so it is the message there are most of. Those who watch from outside send none, and the
Drive takes none from them. What part of the drawing a page shows is sent only while somebody follows it, and only to them.

**When every connection ends at once,** as when the reverse proxy takes new settings, every page comes back by itself in
about a second, each after a time of its own, and sends what it drew meanwhile. The room goes on where it was, or, when it
had closed, reads the file it saved: it knows its own file, so no other one is made.

**Who may.** The Drive decides on each person when they join, again when anybody's access changes, and again each time the
file is read or saved, as with any request (see [Editors](development.md#editors)). A viewer's changes are not taken,
whatever their browser sends. The room saves as somebody who may still change the file, the last who did first.

**Guests and visitors** come over the Drive's own address, under its public prefix. Their page gets an opening from the
Drive when it first asks for the drawing, signed for this link or guest and this file, and there is no connection without
one. It keeps a visitor's name the same when they connect again. A visitor is told nothing of other files, so not what a
copy beside the drawing is called.

**A file that something else wrote.** Before each save, and once a minute, the room looks at the file on the storage: its
time and its length. When they are others than the room knows, it compares what is in it. The same bytes, written again
by a sync say, change nothing. Otherwise the room never writes over it. If anything was drawn since the room opened, it
saves what it has beside it, once however many are there, as `Plan (conflict 2026-01-31 15:04).excalidraw` (the time is
UTC; a second one in that minute gets ` (2)`), and closes. Each page then says what the copy is called, and opens the
file as it is now when asked. The copy is saved as someone who had the drawing open and may put files into its folder.
When there is nobody, or the storage does not take it, each page says so and offers what it has as a download; the room
goes on trying in the background, unless nobody may, and the drawing can be opened again meanwhile. What was replaced
through the Drive itself is in the trash too. Writing the file at the very moment the room replaces it, between its last
look and the storage's move, cannot be seen: WebDAV has no way to ask for that.

**Who was away while it was replaced** has a page with the old drawing, that comes back by itself. The Drive tells it
which line of the drawing it opens: a name that stays while only rooms write the file, one after the other, and is
another after anything else did, also when that was an older version of the drawing. Of another line the page takes and
sends nothing: it says that the drawing was replaced, and offers what it has as a download. The line, with the sums of
the file as it was written last, is in the data folder (`drawings/lines/`).

**Renamed or moved** within its place, a drawing stays open, and is saved where it is. In the trash or in another place
it is closed, and each page offers what it has as a download.

**When the Drive stops,** it saves the open drawings within seven seconds and tells their pages, which come back by
themselves. When it is killed, each page that is still open sends what the file does not have.

**What the page may do.** Its `Content-Security-Policy` allows the Drive's own files, the drawing's images, which are in
the page (`data:` and `blob:`), and the WebSocket. It reaches no other host, shows no other page inside it, and runs no
script but the interface's. A drawing's links open in a new tab, web and mail addresses only.

**Excalidraw** is its published package, `@excalidraw/excalidraw`, changed a little as the interface is built. What is
changed, and why, is at the top of `web/vite-excalidraw.ts`, and the build fails when a new version no longer has what is
changed. To move to another version, change `web/package.json`, build, run `make notices`, look at what its words lack in
Hungarian (`bun test` says), and try the page in a browser.
