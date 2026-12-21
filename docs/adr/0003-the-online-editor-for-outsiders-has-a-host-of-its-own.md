# The online editor for outsiders has a host of its own

Guests, and people with a public link, cannot reach the online editor at its own address: that is behind the project's sign-in. The Drive passes it on to them, at an address on a separate host, `DRIVE_OUTSIDE_OFFICE_URL` (such as `https://office-guests.example.com`), which is a second name of the Drive itself. Only `/s/office/` answers there, and it answers nowhere else.

## Why not under the Drive's own address

The editor's page is a large program that shows documents written by strangers. On the Drive's own origin it would run beside the members' pages: one flaw in it, and a document somebody sent could act on the Drive with the session of whoever opened it. On a host of its own the browser keeps the two apart. No cookie of the Drive's goes there, and the Drive's own policies stay as strict as they are.

## Why not open the editor itself to the internet

The editor answers more than its page needs: converting files, an administration console, figures, settings. Some of it needs no token. The Drive passes on a list of paths, methods, query names and messages, and closes everything else, so what a new version of the editor adds is closed until somebody has looked at it. The Drive also knows at once when access ends, and closes the connection, which the editor alone would keep for hours.

## What follows from it

- The project needs one more host name with a certificate.
- The Drive carries the outsiders' editor traffic, in its own small memory. That is why their number is limited, and the size of the files they open.
- That host sees no cookie, so a request there says who it is for with a ticket in its path. The ticket grants nothing by itself: what the person may do is decided anew for each request.
- A new version of the editor may need something that is not on the list. A test runs the real editor and fails then (`test/office_test.go`).

Members keep reaching the editor directly, at `DRIVE_OFFICE_URL`.
