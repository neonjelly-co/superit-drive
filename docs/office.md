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

## When the file changed meanwhile

A save names the time the editor last read the file. If the storage holds a newer one, the Drive refuses the save and
Collabora asks what to do. Nothing is overwritten. That is what happens when someone changed the file on the storage
directly while it was open.

## New files

Where a member may upload, the sidebar offers Document, Spreadsheet and Presentation. Each is a blank file of that
kind, uploaded like any other file, and then opened in the editor. A name already there keeps both.

## What is not in version 1

- Guests and public links cannot edit.
- No version history, and a save does not put the old bytes in the trash.
- No locks of the Drive's own. Collabora's session is what joins people in one file.
- The worked example runs Collabora CODE `26.04.6.2.1`. CODE is a rolling release. A deployment that needs a supported
  build should use Collabora Online rather than CODE.
