package test

import (
	"bytes"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/neonjelly-co/superit-drive/test/harness"
)

var conflictName = regexp.MustCompile(`^Plan \(conflict \d{4}-\d\d-\d\d \d\d:\d\d\)( \(\d\))?\.excalidraw$`)

// drawn is a drawing with the shape id, as another program writes it.
func drawn(id string) []byte {
	return []byte(strings.Replace(emptyDrawing, "[]", "["+shape(id, "")+"]", 1))
}

// changedByAnother has something else write a drawing, at another second than before: the storage's times are whole.
func changedByAnother(t *testing.T, d *harness.Drive, path string, content []byte) {
	t.Helper()
	time.Sleep(1100 * time.Millisecond)
	d.Storage.Replace(t, path, content)
}

func created(t *testing.T, res harness.Response) {
	t.Helper()
	if res.Status != http.StatusCreated {
		t.Fatalf("got %d %s", res.Status, res.Body)
	}
}

// A drawing is replaced again and again while two people draw. Neither the file nor an earlier copy is ever written
// over, and there is one copy each time, however many are there.
func TestADrawingReplacedTwiceInAMinute(t *testing.T) {
	t.Parallel()
	d := harness.Start(t, reka, bence)
	c, b := d.As(reka), d.As(bence)
	placeID, _ := myFiles(t, d, reka)
	plan := uploadedInto(t, c, placeID, 0, "Plan.excalidraw", []byte(emptyDrawing))
	ok(t, "sharing", share(t, c, placeID, plan.ID, bence, "editor"))
	file := rekasTop + "/Plan.excalidraw"
	copies := map[string]string{}
	for round := range 3 {
		owner, editor := draws(t, c, placeID, plan.ID), draws(t, b, placeID, plan.ID)
		mine := fmt.Sprintf("mine%d", round)
		owner.draw(mine, "")
		editor.next("change")
		switch round {
		case 0, 1:
			changedByAnother(t, d, file, drawn(fmt.Sprintf("theirs%d", round)))
		case 2: // in the Drive itself, which puts the old one into the trash
			time.Sleep(1100 * time.Millisecond)
			created(t, c.Do(t, http.MethodPost, fmt.Sprintf("/api/places/%d/files?name=Plan.excalidraw&existing=replace", placeID), bytes.NewReader(drawn("theirs2"))))
		}
		// The last one to change it is somebody who may not put a file into the folder: the other one's copy it is.
		editor.draw("extra", "")
		m, same := owner.next("closed"), editor.next("closed")
		if m.Why != "replaced" || !conflictName.MatchString(m.Copy) || same.Copy != m.Copy || copies[m.Copy] != "" {
			t.Fatalf("round %d: told %+v and %+v, after %v", round, m, same, copies)
		}
		copies[m.Copy] = mine
		holds(t, d, file, fmt.Sprintf("theirs%d", round))
	}
	n := 0
	for _, it := range list(t, c, placeID, 0).Items {
		if mine := copies[it.Name]; mine != "" {
			n++
			if ids, _ := shapesIn(t, d, rekasTop+"/"+it.Name); !slices.Contains(ids, "extra") || !slices.Contains(ids, mine) {
				t.Errorf("%s has %v", it.Name, ids)
			}
			if o := draws(t, c, placeID, it.ID).opened; len(o.Elements) < 2 {
				t.Errorf("the copy opens with %d shapes", len(o.Elements))
			}
		}
	}
	if n != 3 {
		t.Errorf("%d copies are listed, not 3", n)
	}
}

// Whoever has only the file may put nothing beside it: they are told that there is no copy, and nothing is made in a
// folder that is not theirs.
func TestADrawingReplacedWithNobodyThereWhoMaySaveACopy(t *testing.T) {
	t.Parallel()
	d := harness.Start(t, reka, bence)
	c := d.As(reka)
	placeID, _ := myFiles(t, d, reka)
	plan := uploadedInto(t, c, placeID, 0, "Plan.excalidraw", []byte(emptyDrawing))
	ok(t, "sharing", share(t, c, placeID, plan.ID, bence, "editor"))
	p := draws(t, d.As(bence), placeID, plan.ID)
	p.draw("mine", "")
	changedByAnother(t, d, rekasTop+"/Plan.excalidraw", drawn("theirs"))
	if m := p.next("closed"); m.Why != "replaced" || m.Copy != "" || m.CopyWhy != "no-access" {
		t.Fatalf("told %+v", m)
	}
	if n := len(list(t, c, placeID, 0).Items); n != 1 {
		t.Errorf("there are %d files", n)
	}
}

// Renamed, moved and with its folder renamed while people draw: they stay, are told the name, and the next save goes to
// where the file is.
func TestADrawingRenamedAndMovedWhileItIsOpen(t *testing.T) {
	t.Parallel()
	d := harness.Start(t, reka)
	c := d.As(reka)
	placeID, _ := myFiles(t, d, reka)
	plan := uploadedInto(t, c, placeID, 0, "Plan.excalidraw", []byte(emptyDrawing))
	var work itemJSON
	newFolder(t, c, placeID, 0, "Work").JSON(t, &work)
	p := draws(t, c, placeID, plan.ID)
	p.draw("a", "")
	ok(t, "renaming", rename(t, c, placeID, plan.ID, "Plan 2.excalidraw"))
	ok(t, "moving", move(t, c, placeID, plan.ID, work.ID))
	ok(t, "renaming the folder", rename(t, c, placeID, work.ID, "Projects"))
	if m := p.next("name", "closed"); m.Name != "Plan 2.excalidraw" {
		t.Fatalf("told %+v", m)
	}
	p.draw("b", "")
	holds(t, d, rekasTop+"/Projects/Plan 2.excalidraw", "a", "b")
	for _, old := range []string{"Plan.excalidraw", "Plan 2.excalidraw", "Work/Plan 2.excalidraw"} {
		if _, there := d.Storage.Get(t, rekasTop+"/"+old); there {
			t.Errorf("%s is there", old)
		}
	}
}

// The storage goes back to an older snapshot under an open drawing: what was drawn since is in the copy. And the line
// that a page knows the drawing by stays from one opening to the next, but not over such a change.
func TestAnOlderDrawingIsRestoredWhileItIsOpen(t *testing.T) {
	t.Parallel()
	d := harness.Start(t, reka)
	c := d.As(reka)
	placeID, _ := myFiles(t, d, reka)
	plan := uploadedInto(t, c, placeID, 0, "Plan.excalidraw", drawn("old"))
	file := rekasTop + "/Plan.excalidraw"
	p := draws(t, c, placeID, plan.ID)
	line := p.opened.Line
	p.draw("new", "")
	p.leave()
	holds(t, d, file, "old", "new")
	d.Restart(t, nil)
	c = d.As(reka)
	p = draws(t, c, placeID, plan.ID)
	if p.opened.Line != line || line == "" {
		t.Fatalf("the line was %q, and is %q", line, p.opened.Line)
	}
	p.draw("newer", "")
	changedByAnother(t, d, file, drawn("old"))
	m := p.next("closed")
	if m.Why != "replaced" || m.Copy == "" {
		t.Fatalf("told %+v", m)
	}
	holds(t, d, file, "old")
	holds(t, d, rekasTop+"/"+m.Copy, "old", "new", "newer")
	if p = draws(t, c, placeID, plan.ID); p.opened.Line == line || len(p.opened.Elements) != 1 {
		t.Fatalf("opened again as %+v", p.opened)
	}
}

// Someone taken out of a shared folder neither gets nor changes anything from that moment on.
func TestAMemberRemovedWhileTheyDraw(t *testing.T) {
	t.Parallel()
	d := harness.Start(t, reka, bence)
	c := d.As(reka)
	team := madeSharedFolder(t, c, "Team")
	ok(t, "adding", sendJSON(t, c, http.MethodPut, fmt.Sprintf("/api/places/%d/access/members/%s", team.ID, bence.UserID), map[string]string{"role": "editor"}))
	plan := uploadedInto(t, c, team.ID, 0, "Plan.excalidraw", []byte(emptyDrawing))
	owner, editor := draws(t, c, team.ID, plan.ID), draws(t, d.As(bence), team.ID, plan.ID)
	editor.draw("his", "")
	owner.next("change")
	ok(t, "removing", c.Do(t, http.MethodDelete, fmt.Sprintf("/api/places/%d/access/members/%s", team.ID, bence.UserID), nil))
	if m := editor.next("closed", "change"); m.Why != "no-access" {
		t.Fatalf("told %+v", m)
	}
	owner.draw("hers", "")
	for _, m := range editor.heard {
		if strings.Contains(m, "hers") {
			t.Error("he got what was drawn after he was removed")
		}
	}
}
