# Office documents

With an online editor configured, a member opens a document, spreadsheet or presentation in the browser and changes it
there. The file stays an ordinary file on the Drive storage, with its name, and everything given on it stays. A save
replaces the bytes. The old bytes are not kept in the trash, and there is no history of versions: a Storage Box
snapshot is the way back to an earlier copy.

Version 1 opens `.docx`, `.xlsx`, `.pptx`, `.odt`, `.ods` and `.odp`, and `.csv`. A viewer opens the file read-only.
Guests and visitors with a public link open files in it too, once it has an address for
them (see [Guests and visitors](#guests-and-visitors)); without one they download. Two members who open the same file edit it together: the
editor joins them into one session. The Drive does not lock the file itself.

The editor is Collabora Online (the CODE image). The Drive does not run it. Whoever runs the Drive runs Collabora
beside it and sets the four [settings](settings.md). With `DRIVE_OFFICE_URL` empty, nothing here is offered and the
Drive runs as it does without an editor.

## How a file is opened

The member's browser talks to the Drive as usual, and to Collabora at `DRIVE_OFFICE_URL`, which sits behind the same
sign-in. Collabora then calls the Drive back, at `DRIVE_WOPI_ADDRESS`, for that one file. Each call carries a token
the Drive made for that member and that file. The token lasts ten hours. Every call checks the member list and the
access again, so a token grants nothing once the access is taken away or the member has left.

`DRIVE_WOPI_LISTEN` is a second listener, for those calls only. It must be reachable by Collabora and by nothing else:
do not publish it through the reverse proxy, and do not put it on an address the internet can open. On the worked
example the two containers share Compose's network, and the listener is not mapped to the host.

The Drive reads `DRIVE_OFFICE_DISCOVERY_URL` to learn which files the editor opens. A failed reading keeps the last
one that worked. Until one has worked, editing is unavailable and the Drive tries again every few seconds, then every
ten minutes.

## What the editor may ask, and who for

Every call names one file and carries a token. The token says who it was made for (a member by user id, a guest or a
public link by its id in the index), which file, and until when, signed with a key made from `DRIVE_HEADER_SECRET`. It
says nothing of what they may do, and holds no secret: not the link's address, not the guest's session. The Drive reads
everything else anew at every call, and at a save or a wait in line once more when it is over: the member list, the
guest or the link, where the file is now, and what is given there.

| The editor's call | Member | Guest | Visitor with a public link |
|---|---|---|---|
| `GET /wopi/files/{file}` (CheckFileInfo), `GET …/contents` (GetFile) | who may download the file | viewer or editor of the file | through a view link on it or a folder above it; never an upload-only link |
| `POST …/contents`, `X-WOPI-Override: PUT` (PutFile) | editor of the file | editor of the file | never |
| `POST /wopi/files/{file}`, `RENAME_FILE` | who may rename it in the Drive | who may rename it in the Drive | never |
| Any other `X-WOPI-Override`: locks, `PUT_RELATIVE` (save as), `DELETE` and the rest | never: 501 | never: 501 | never: 501 |

A token that was altered, has ended, or is for another file is answered 401. Whoever may not do what is asked, or no
longer, is answered 404, as for a file that is not there. So is every call for a guest or a visitor while
`DRIVE_OUTSIDE_EDITORS` is off, or while Superit Office takes no outsiders.

Everyone who has a file open sees who else has (names and ids in CheckFileInfo), so none of it says more than it must:

- **Names.** A member is shown by their display name. One who has none, or whose display name holds an email address,
  gets a made-up name, such as "Alpine Wanderer". So does a guest, as "Alpine Wanderer (guest)", and anyone who came
  with a link, as "Alpine Wanderer (visitor)", in the language each opened the file in. No email address is ever shown.
  A member's and a guest's made-up name is always the same; a visitor's is another each time they open a file, as
  several people may share one link.
- **Ids.** The editor knows a person by a made-up id too, a member as well: 32 characters made with a key from
  `DRIVE_HEADER_SECRET`. It never sees a user id in CheckFileInfo. The file's owner is only "project" to an outsider.

## Guests and visitors

With `DRIVE_OUTSIDE_OFFICE_URL` set, the Drive passes the editor on to guests and visitors, who cannot reach it at its
own address, behind the sign-in. That is a second host for the Drive itself, and why it is one is in
[ADR 0003](adr/0003-the-online-editor-for-outsiders-has-a-host-of-its-own.md). Everything is the same for members.

With that setting empty, or `DRIVE_OUTSIDE_EDITORS` off, nothing of it is there: guests and visitors download.

**What they can do.** It is the same on a phone, where the editor has a screen of its own for small windows.

- **A guest** opens the files the editor takes by their names, wherever they see them, and changes them there if they are
  an editor of the file. Where they may upload, they also have New (Document, Spreadsheet, Presentation). A new file is an upload of
  theirs like any other: the same names and limits, labelled with their address, and counted as a use of their invitation.
  The blank files are at `/s/guest/templates/`, for a guest who is signed in.
- **A visitor with a view link** has Open beside Download, for a file at any depth in the linked folder. They read, search,
  copy, print, present and download, also as a PDF, and change nothing. An upload-only link has nothing of this.

**When a file does not open**, the page says why, in the person's language, and offers the download: it is too large, or too
many documents are open (then with Try again). When access has ended there is no download, and the page says that the link
does not work, or that the file is no longer shared with them.

**What the reverse proxy does.** It passes that host on to the Drive's own port, without sign-in, with the `Host` header
as it came, and lets WebSockets through. It removes `Drive-Secret`, `Remote-*` and the sign-in's cookies that a browser
sends. It need only pass on `/s/office/`: the Drive answers 404 to anything else on that host, and to `/s/office/` on
any other. The editor itself must allow the Drive's own address to show it in a frame (Collabora's
`net.frame_ancestors`), and stays closed to the internet.

**Who the address is for.** It holds a ticket, `/s/office/<ticket>/`, which names one guest or one link by its id, signed,
never the link's address or the guest's session. It lasts between nine and ten hours, as the editor's own token does,
so that a page can connect again as long as its token is good, and no longer. It is the same for all documents that
person opens within the hour, so the browser fetches the editor's files once. By itself it only gets those files, which
are the same for everyone. Each request is decided by what the person may do at that moment, and beyond that:

| Request | Needs |
|---|---|
| The editor's own files | that the guest or the link may open something here now |
| The page (`POST …/cool.html`), and the connection (`…/cool/ws`) | the file's token, for the same person and file; an `Origin` of the Drive, or of the editor's host |
| A download (an export, a print), a video in the document, what was copied | that the person has that file open now, over such a connection |
| Putting a picture in, pasting something large | the same, and that they may change the file |

The last two carry no token in the editor's own page, so the open connection stands for it.

**What is passed on.** Only the paths above, with the query names the editor's page uses, each once. The path, the query and the
headers sent to the editor are made anew, with no cookie, no `Drive-Secret`, `Remote-*` or `X-Forwarded-*`, and the
members' address of the editor as `Host`. In the page and in its lists of languages, the addresses of the
editor's files are put under the ticket. Converting, the console, figures, settings, signing and anything unknown are
answered 404.

**The messages on the connection** are read, and passed on from a list, by their first word (`internal/office/messages.go`).
A viewer's list is what the page needs to show a file, move about in it, search it, copy from it, present it and download
it. A guest who may edit has the words for editing besides, and of the editor's commands (`uno`) all but those that
reach past the document or fetch an address. It is a list and not a list of what is closed, because a new version may
add a message that does more than anyone here knows. A message that is not on it is left out, and the connection goes on. So
closed to outsiders are the assistant, links to other documents, slides taken out of another presentation, saving to
another place and older versions. A visitor cannot answer the editor's dialogs, so what needs one (an EPUB, a PDF with choices, the
word count on a phone) does nothing for them.

**Limits.** At most 20 files are open in the editor for all outsiders together, 5 for each guest and 15 for each link
(the same file open twice counts twice). An open file costs the editor about 35 to 50 MB, and each further person on it 4
to 6 MB, so twenty fit in what it is counted at.
Members are not counted, and open files whatever the outsiders do. A file above 20 MB is not opened for an outsider.
Whoever is over a limit is told so on the page, with the download. When others took the last place between the page and
its connection (people who came through one link at the same moment), the editor is told that the session is over, and
the page loads again to say why. A connection that comes back later, after it was lost, waits for a place instead.

**When access ends** (the link or the invitation removed or over, sharing outside switched off, the file in the trash, the
guest signed out everywhere), the connection is closed at once and the page says so. What the editor had not saved is
lost. A guest who may only view from now on is connected again, as a viewer. One who may edit from now on opens the
file again for that.

After the Drive restarts, the page connects again when the person clicks in the document.

**Uses.** Opening a file is one use of the link, or of the guest's invitations. What the editor asks for after that, and
connecting again, is none. The files themselves are read in the outsiders' line for transfers, and the editor's own
files, about ninety for one page, have a line of their own.

## When the file changed meanwhile

A save names the time the editor last read the file. If the storage holds a newer one, the Drive refuses the save and
Collabora asks what to do. Nothing is overwritten. That is what happens when someone changed the file on the storage
directly while it was open.

## New files

Where a member may upload, the sidebar offers Document, Spreadsheet and Presentation. Each is a blank file of that
kind (an empty A4 page, a sheet named Sheet1, one widescreen slide), uploaded like any other file, and then opened in the
editor. A name already there keeps both.

## Renaming

The editor page is the editor alone: its title bar shows the file's name, and its close button goes back to the
folder. When the file cannot be opened, the reason is shown with a button back to the Drive.

Clicking the name in the title bar renames the file, for whoever may rename it in the Drive (an editor of the folder
it is in), and no one else: for the rest the name is read-only (`UserCanRename` in CheckFileInfo). It is the same
rename as in the Drive, under the same rules, and it changes the file's name only, not the title inside the document.

- The file keeps its extension. A name typed with it ("Q3 budget.xlsx") or without it ("Q3 budget") both make
  "Q3 budget.xlsx".
- A name already in the folder is refused with the Drive's own reason, and the name stays as it was.
- Collabora saves the file first if it has changes, renames it, then reloads it for everyone who has it open.

On the wire: `POST /wopi/files/{file}` with `X-WOPI-Override: RENAME_FILE` and the name in UTF-7 in
`X-WOPI-RequestedName`. The body is the document, already saved, and is not read. A refused name is answered 428 with
the reason as `Message`: Collabora shows that to the person, and ignores `X-WOPI-InvalidFileNameError`. The reason is
in English unless Collabora's call names another language.

A file renamed in the Drive while it is open in the editor keeps its old name in the editor's title bar until it is
opened again. Saving still works: the editor knows the file by its id, not its name.

## What is not in version 1

- Visitors with a public link cannot change a file, whatever the link.
- No version history, and a save does not put the old bytes in the trash.
- No locks of the Drive's own. Collabora's session is what joins people in one file.
- The worked example runs Collabora CODE `26.04.6.2.1`. CODE is a rolling release. A deployment that needs a supported
  build should use Collabora Online rather than CODE.
