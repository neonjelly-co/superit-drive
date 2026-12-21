# Office documents

With an online editor configured, a member opens a document, spreadsheet or presentation in the browser and changes it
there. The file stays an ordinary file on the Drive storage, with its name, and everything given on it stays. A save
replaces the bytes. The old bytes are not kept in the trash, and there is no history of versions: a Storage Box
snapshot is the way back to an earlier copy.

Version 1 opens `.docx`, `.xlsx`, `.pptx`, `.odt`, `.ods` and `.odp`, and `.csv`. A viewer opens the file read-only.
A guest and a visitor with a public link keep downloading. Two members who open the same file edit it together: the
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

**Superit Office takes no guests or visitors yet.** No page opens a file in it for them, and their tokens are refused.
What is above for them, and below, is how it will be once it does:

- **Names.** Everyone who has the file open sees a guest as their address, marked as a guest, and anyone who came with
  a link as "Visitor through a link", in the language each opened the file in. An outsider is not told the user id of
  the file's owner.
- **Uses.** Opening a file is one use of the link, or of the guest's invitations. What the editor asks for after that,
  and connecting again, is none.
- **Their files** are read in the outsiders' line for transfers.

## When the file changed meanwhile

A save names the time the editor last read the file. If the storage holds a newer one, the Drive refuses the save and
Collabora asks what to do. Nothing is overwritten. That is what happens when someone changed the file on the storage
directly while it was open.

## New files

Where a member may upload, the sidebar offers Document, Spreadsheet and Presentation. Each is a blank file of that
kind, uploaded like any other file, and then opened in the editor. A name already there keeps both.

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

- Guests and public links cannot edit.
- No version history, and a save does not put the old bytes in the trash.
- No locks of the Drive's own. Collabora's session is what joins people in one file.
- The worked example runs Collabora CODE `26.04.6.2.1`. CODE is a rolling release. A deployment that needs a supported
  build should use Collabora Online rather than CODE.
