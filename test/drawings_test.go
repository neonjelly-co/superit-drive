package test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/neonjelly-co/superit-drive/test/harness"
)

// Drawings over HTTP and the storage: what a browser with one open sends and gets, and what the file holds then. How a
// room puts changes together, and when it saves, is in internal/drawings.

// pen is a browser with a drawing open.
type pen struct {
	t  *testing.T
	ws *websocket.Conn
	n  int
	// opened is the drawing as it was sent first.
	opened penMessage
	// heard is every message that came, as it came.
	heard []string
}

type penMessage struct {
	Type     string           `json:"type"`
	May      string           `json:"may"`
	Name     string           `json:"name"`
	Why      string           `json:"why"`
	Line     string           `json:"line"`
	Copy     string           `json:"copy"`
	CopyWhy  string           `json:"copyWhy"`
	State    string           `json:"state"`
	N        int              `json:"n"`
	Refused  []any            `json:"refused"`
	Images   []string         `json:"images"`
	Elements []map[string]any `json:"elements"`
	You      int              `json:"you"`
	People   []struct {
		ID, Who int
		Name    string
	} `json:"people"`
	Pointers []struct {
		ID       int
		X, Y     *float64
		Selected []string
	} `json:"pointers"`
}

func drawingPath(placeID, itemID int64) string {
	return fmt.Sprintf("/api/places/%d/items/%d/drawing", placeID, itemID)
}

// draws opens a drawing.
func draws(t *testing.T, c *harness.Client, placeID, itemID int64) *pen {
	t.Helper()
	ws, status := c.WebSocket(t, drawingPath(placeID, itemID))
	if ws == nil {
		t.Fatalf("the drawing was refused: %d", status)
	}
	p := &pen{t: t, ws: ws}
	p.opened = p.next("open", "closed")
	return p
}

// next is the next message of a type. The connection must bring it within 20 seconds: a save is made after ten.
func (p *pen) next(types ...string) penMessage {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for {
		kind, b, err := p.ws.Read(ctx)
		if err != nil {
			p.t.Fatalf("no message %v came: %v", types, err)
		}
		p.heard = append(p.heard, string(b))
		m := penMessage{Type: "image bytes"}
		if kind == websocket.MessageText {
			m = penMessage{}
			if err := json.Unmarshal(b, &m); err != nil {
				p.t.Fatalf("%v: %s", err, b)
			}
		}
		if what := map[string]string{"open": "change", "change": "change", "pointers": "pointers"}[m.Type]; what != "" {
			_ = p.ws.Write(ctx, websocket.MessageText, []byte(`{"type":"got","of":"`+what+`"}`)) // as the page does
		}
		if slices.Contains(types, m.Type) {
			return m
		}
	}
}

func (p *pen) send(binary bool, message string) {
	p.t.Helper()
	kind := websocket.MessageText
	if binary {
		kind = websocket.MessageBinary
	}
	if err := p.ws.Write(context.Background(), kind, []byte(message)); err != nil {
		p.t.Fatal(err)
	}
}

// draw puts a shape in the drawing and waits until the Drive has it.
func (p *pen) draw(id string, more string) {
	p.t.Helper()
	p.n++
	p.send(false, fmt.Sprintf(`{"type":"change","n":%d,"elements":[%s]}`, p.n, shape(id, more)))
	if m := p.next("taken"); m.N != p.n || len(m.Refused) != 0 {
		p.t.Fatalf("%s was taken as %+v", id, m)
	}
}

// refused tries to put a shape in the drawing as somebody who may only watch, who is told that it is not in it.
func (p *pen) refused(id string) {
	p.t.Helper()
	p.n++
	p.send(false, fmt.Sprintf(`{"type":"change","n":%d,"elements":[%s]}`, p.n, shape(id, "")))
	if m := p.next("taken"); m.N != p.n || fmt.Sprint(m.Refused) != "[map[id:"+id+" why:view]]" {
		p.t.Fatalf("%s was taken as %+v", id, m)
	}
}

func shape(id, more string) string {
	return fmt.Sprintf(`{"id":%q,"type":"rectangle","x":1,"y":2,"width":30,"height":40,"index":"a%d","version":1,"versionNonce":1%s}`,
		id, len(id)%10, more)
}

func (p *pen) leave() { _ = p.ws.Close(websocket.StatusGoingAway, "") }

const emptyDrawing = `{"type":"excalidraw","version":2,"source":"","elements":[],"appState":{},"files":{}}`

// shapesIn are the ids of the shapes in a drawing on the storage, and of its images.
func shapesIn(t *testing.T, d *harness.Drive, path string) (ids, images []string) {
	t.Helper()
	content, there := d.Storage.Get(t, path)
	if !there {
		return nil, nil
	}
	var f struct {
		Type     string                  `json:"type"`
		Elements []struct{ ID string }   `json:"elements"`
		Files    map[string]*imageInFile `json:"files"`
	}
	if err := json.Unmarshal([]byte(content), &f); err != nil || f.Type != "excalidraw" {
		t.Fatalf("%s is no drawing (%v): %.200s", path, err, content)
	}
	for _, e := range f.Elements {
		ids = append(ids, e.ID)
	}
	for id := range f.Files {
		images = append(images, id)
	}
	return ids, images
}

type imageInFile struct{ DataURL string }

func holds(t *testing.T, d *harness.Drive, path string, want ...string) {
	t.Helper()
	harness.EventuallyWithin(t, 15*time.Second, fmt.Sprintf("%s holds %v", path, want), func() bool {
		ids, _ := shapesIn(t, d, path)
		return slices.Equal(ids, want)
	})
}

func TestADrawingIsDrawnSavedAndOpenedAgain(t *testing.T) {
	t.Parallel()
	d := harness.Start(t, reka)
	c := d.As(reka)
	placeID, _ := myFiles(t, d, reka)
	folder := madeFolder(t, c, placeID, 0, "Plans")
	plan := uploadedInto(t, c, placeID, 0, "Plan.excalidraw", []byte(emptyDrawing))

	// Superit Office is not there, and drawings are.
	if res := c.Get(t, "/api/editors"); !strings.Contains(string(res.Body), `{"name":"drawings","extensions":["excalidraw"]}`) {
		t.Fatalf("the editors: %s", res.Body)
	}
	page := c.Get(t, fmt.Sprintf("/drawing?place=%d&item=%d", placeID, plan.ID))
	if policy := page.Header.Get("Content-Security-Policy"); !strings.HasPrefix(policy, "default-src 'none'; script-src 'self'; ") ||
		!strings.Contains(policy, "connect-src 'self' ws://drive.test;") {
		t.Fatalf("the page's policy: %q", policy)
	}
	if res := c.Get(t, drawingPath(placeID, plan.ID)); res.Status != http.StatusOK || !strings.Contains(string(res.Body), `"canWrite":true`) {
		t.Fatalf("asked before opening: %d %s", res.Status, res.Body)
	}

	p := draws(t, c, placeID, plan.ID)
	if p.opened.May != "change" || p.opened.Name != "Plan.excalidraw" || len(p.opened.Elements) != 0 {
		t.Fatalf("opened as %+v", p.opened)
	}
	picture := `{"id":"f1","mimeType":"image/png","dataURL":"data:image/png;base64,` + strings.Repeat("iVBOR", 200_000) + `","created":1}`
	p.send(true, picture)
	if m := p.next("image"); m.Why != "" {
		t.Fatalf("the image was not taken: %q", m.Why)
	}
	p.draw("one", `,"fileId":"f1"`)
	// Saved ten seconds after the last change, while it is open.
	for p.next("save").State != "saved" {
	}
	holds(t, d, rekasTop+"/Plan.excalidraw", "one")

	// Renamed and moved while it is open: the next save goes to where it is now, and nowhere else.
	ok(t, "renaming", rename(t, c, placeID, plan.ID, "Plan 2.excalidraw"))
	ok(t, "moving", move(t, c, placeID, plan.ID, folder.ID))
	p.draw("second", "")
	p.leave()
	holds(t, d, rekasTop+"/Plans/Plan 2.excalidraw", "one", "second")
	if _, there := d.Storage.Get(t, rekasTop+"/Plan.excalidraw"); there {
		t.Fatal("it was saved under its old name too")
	}

	p = draws(t, c, placeID, plan.ID)
	if len(p.opened.Elements) != 2 || !slices.Equal(p.opened.Images, []string{"f1"}) || p.opened.Name != "Plan 2.excalidraw" {
		t.Fatalf("opened again as %+v", p.opened)
	}
	p.send(false, `{"type":"want","images":["f1"]}`)
	p.next("image bytes")

	// The Drive stopping saves what is open, and whoever has it is told.
	p.draw("other", "")
	d.Stop(t)
	if m := p.next("closed"); m.Why != "restarting" {
		t.Fatalf("told %+v", m)
	}
	holds(t, d, rekasTop+"/Plans/Plan 2.excalidraw", "one", "other", "second")
	if strings.Contains(d.Logs(), "level=ERROR") {
		t.Fatalf("something went wrong:\n%s", d.Logs())
	}
	d.Restart(t, nil)
	if got := draws(t, d.As(reka), placeID, plan.ID); len(got.opened.Elements) != 3 {
		t.Fatalf("after a restart it has %d shapes", len(got.opened.Elements))
	}
}

func TestWhoMayDoWhatWithADrawing(t *testing.T) {
	t.Parallel()
	d := harness.Start(t, reka, bence)
	c := d.As(reka)
	placeID, _ := myFiles(t, d, reka)
	plan := uploadedInto(t, c, placeID, 0, "Plan.excalidraw", []byte(emptyDrawing))
	path := drawingPath(placeID, plan.ID)

	// Not without access, not from another site's page, and not without signing in.
	if _, status := d.As(bence).WebSocket(t, path); status != http.StatusNotFound {
		t.Fatalf("without access: %d", status)
	}
	for _, origin := range []string{"https://evil.example", ""} {
		if _, status := c.From(origin).WebSocket(t, path); status != http.StatusForbidden {
			t.Fatalf("from a page at %q: %d", origin, status)
		}
	}
	if _, status := d.WithHeaders(http.Header{"Origin": {d.Address}}).WebSocket(t, path); status == http.StatusSwitchingProtocols {
		t.Fatal("without signing in")
	}

	// A viewer watches, and nothing they send counts.
	ok(t, "sharing", share(t, c, placeID, plan.ID, bence, "viewer"))
	if res := d.As(bence).Get(t, path); !strings.Contains(string(res.Body), `"canWrite":false`) {
		t.Fatalf("a viewer asks: %s", res.Body)
	}
	viewer, editor := draws(t, d.As(bence), placeID, plan.ID), draws(t, c, placeID, plan.ID)
	if viewer.opened.May != "view" {
		t.Fatalf("opened as %+v", viewer.opened)
	}
	viewer.refused("planted")
	editor.draw("mine", "")
	if m := viewer.next("change"); len(m.Elements) != 1 || m.Elements[0]["id"] != "mine" {
		t.Fatalf("a viewer sees %+v", m)
	}

	// Access taken away ends it at once.
	ok(t, "taking the access away", unshare(t, c, placeID, plan.ID, bence))
	if m := viewer.next("closed"); m.Why != "no-access" {
		t.Fatalf("told %+v", m)
	}

	// An editor made a viewer goes on watching, and what they drew before that is saved.
	ok(t, "sharing again", share(t, c, placeID, plan.ID, bence, "editor"))
	was := draws(t, d.As(bence), placeID, plan.ID)
	was.draw("bences", "")
	ok(t, "making them a viewer", share(t, c, placeID, plan.ID, bence, "viewer"))
	if m := was.next("may"); m.May != "view" {
		t.Fatalf("told %+v", m)
	}
	was.refused("too late")
	editor.leave()
	was.leave()
	holds(t, d, rekasTop+"/Plan.excalidraw", "mine", "bences")
}

// The others in a drawing learn a person's name, as the Drive has it, and nothing else of them.
func TestWhoElseHasADrawingOpen(t *testing.T) {
	t.Parallel()
	d := harness.Start(t, reka, bence)
	c := d.As(reka)
	placeID, _ := myFiles(t, d, reka)
	plan := uploadedInto(t, c, placeID, 0, "Plan.excalidraw", []byte(emptyDrawing))
	ok(t, "sharing", share(t, c, placeID, plan.ID, bence, "viewer"))
	owner, viewer := draws(t, c, placeID, plan.ID), draws(t, d.As(bence), placeID, plan.ID)
	people := viewer.next("people")
	if len(people.People) != 2 || people.You != 2 || people.People[0].Name != reka.DisplayName || people.People[1].Name != bence.DisplayName {
		t.Fatalf("told %+v", people)
	}
	owner.send(false, `{"type":"pointer","x":12.5,"y":-3,"name":"Somebody else","id":2}`)
	if m := viewer.next("pointers"); len(m.Pointers) != 1 || m.Pointers[0].ID != 1 || *m.Pointers[0].X != 12.5 {
		t.Fatalf("told %+v", m)
	}
	viewer.send(false, `{"type":"pointer","x":1,"y":1}`)
	kind, b, err := owner.ws.Read(t.Context())
	for err == nil && !strings.Contains(string(b), `"pointers"`) {
		for _, secret := range []string{bence.Email, bence.UserID, reka.Email, reka.UserID} {
			if strings.Contains(string(b), secret) {
				t.Errorf("a message has %q: %s", secret, b)
			}
		}
		kind, b, err = owner.ws.Read(t.Context())
	}
	if err != nil || kind != websocket.MessageText || string(b) != `{"pointers":[{"id":2,"x":1,"y":1,"tool":"pointer","down":false}],"type":"pointers"}` {
		t.Fatalf("told %s: %v", b, err)
	}
	owner.leave()
	if m := viewer.next("people"); len(m.People) != 1 {
		t.Fatalf("told %+v", m)
	}
}

// Nobody learns an email address or a user id from having a drawing open with others, whatever the member list has for
// a name, and whatever any of them does.
func TestNoAddressIsToldInADrawing(t *testing.T) {
	t.Parallel()
	kata := harness.Member{UserID: "u-kata-17", Email: "kata@example.com", DisplayName: "kata@example.com", Role: "member"}
	imre := harness.Member{UserID: "u-imre-18", Email: "imre@example.com", DisplayName: "Imre <Imre@Example.com>", Role: "member"}
	lili := harness.Member{UserID: "u-lili-19", Email: "lili@example.com", DisplayName: "U-Lili-19", Role: "member"}
	everyone := []harness.Member{reka, bence, kata, imre, lili}
	d := harness.Start(t, everyone...)
	c := d.As(reka)
	placeID, _ := myFiles(t, d, reka)
	plan := uploadedInto(t, c, placeID, 0, "Plan.excalidraw", []byte(emptyDrawing))
	for i, m := range everyone[1:] {
		ok(t, "sharing", share(t, c, placeID, plan.ID, m, []string{"editor", "viewer"}[i%2]))
	}
	var pens []*pen
	for _, m := range everyone {
		pens = append(pens, draws(t, d.As(m), placeID, plan.ID))
	}
	// The three have made-up names, the same whenever they come, and in each language.
	called := func(p *pen) (names []string) {
		for _, one := range p.next("people").People {
			names = append(names, one.Name)
		}
		return names
	}
	names := called(pens[4])
	if len(names) != 5 || names[0] != reka.DisplayName || names[1] != bence.DisplayName {
		t.Fatalf("they are called %q", names)
	}
	for _, name := range names[2:] {
		if len(strings.Fields(name)) != 2 {
			t.Errorf("somebody is called %q", name)
		}
	}
	magyar, status := d.As(kata).WebSocket(t, drawingPath(placeID, plan.ID)+"?lang=hu")
	if magyar == nil {
		t.Fatalf("refused: %d", status)
	}
	again := &pen{t: t, ws: magyar}
	again.opened = again.next("open")
	if in := called(again); len(in) != 6 || in[0] != reka.DisplayName || in[2] != in[5] || in[2] == names[2] || len(strings.Fields(in[2])) < 2 {
		t.Errorf("in Hungarian they are called %q, in English %q", in, names)
	}
	again.leave()
	for i, p := range pens {
		p.send(false, fmt.Sprintf(`{"type":"pointer","x":%d,"y":1,"tool":"laser","down":true,"selected":["s"]}`, i))
	}
	pens[1].send(true, `{"id":"f1","mimeType":"image/png","dataURL":"data:image/png;base64,AAAA"}`)
	pens[1].draw("s", `,"fileId":"f1"`)
	pens[0].send(false, `{"type":"want","images":["f1"]}`)
	pens[0].next("image bytes")
	ok(t, "taking the access away", unshare(t, c, placeID, plan.ID, imre))
	pens[3].next("closed")
	pens[1].leave()
	for _, i := range []int{0, 2, 4} {
		for len(pens[i].next("people").People) != 3 {
		}
	}
	pens[0].next("save")
	n := 0
	for i, p := range pens {
		for _, m := range p.heard {
			n++
			for _, of := range everyone {
				for _, secret := range []string{of.Email, of.UserID, "example.com"} {
					if strings.Contains(strings.ToLower(m), strings.ToLower(secret)) {
						t.Errorf("person %d is told %q: %s", i, secret, m)
					}
				}
			}
		}
	}
	if n < 30 {
		t.Errorf("only %d messages were looked at", n)
	}
}

// Every connection is closed at once, as the reverse proxy does when its settings change, before anything is saved:
// everyone is back in the same drawing, nothing is lost, and the file is the only one.
func TestEveryDrawingIsCutOffAtOnce(t *testing.T) {
	t.Parallel()
	d := harness.Start(t, reka, bence)
	c := d.As(reka)
	placeID, _ := myFiles(t, d, reka)
	plan := uploadedInto(t, c, placeID, 0, "Plan.excalidraw", []byte(emptyDrawing))
	ok(t, "sharing", share(t, c, placeID, plan.ID, bence, "editor"))
	who := []*harness.Client{c, d.As(bence), c, d.As(bence)}
	pens := make([]*pen, len(who))
	var want []string
	for round := range 6 {
		for i := range who {
			for tries := 0; ; tries++ {
				pens[i] = draws(t, who[i], placeID, plan.ID)
				// A room that ends at this very moment says "restarting", and the page comes again.
				if o := pens[i].opened; o.Type == "open" {
					break
				} else if o.Why != "restarting" || tries == 20 {
					t.Fatalf("round %d: told %+v", round, o)
				}
				time.Sleep(100 * time.Millisecond)
			}
			for _, id := range want {
				if !slices.ContainsFunc(pens[i].opened.Elements, func(e map[string]any) bool { return e["id"] == id }) {
					t.Fatalf("round %d: %s is lost", round, id)
				}
			}
		}
		for i, p := range pens {
			id := strings.Repeat("s", i+1) + fmt.Sprint(round)
			want = append(want, id)
			p.draw(id, "")
		}
		for _, p := range pens {
			_ = p.ws.CloseNow()
		}
		time.Sleep(time.Duration(round) * 20 * time.Millisecond)
	}
	harness.EventuallyWithin(t, 15*time.Second, "everything is saved", func() bool {
		ids, _ := shapesIn(t, d, rekasTop+"/Plan.excalidraw")
		slices.Sort(ids)
		return slices.Equal(ids, slices.Sorted(slices.Values(want)))
	})
	if _, items := myFiles(t, d, reka); len(items) != 1 {
		t.Errorf("there are other files too: %+v", items)
	}
}

func TestADrawingChangedElsewhereIsNotOverwritten(t *testing.T) {
	t.Parallel()
	d := harness.Start(t, reka)
	c := d.As(reka)
	placeID, _ := myFiles(t, d, reka)
	plan := uploadedInto(t, c, placeID, 0, "Plan.excalidraw", []byte(emptyDrawing))
	p := draws(t, c, placeID, plan.ID)
	time.Sleep(1100 * time.Millisecond) // the storage's times are whole seconds
	theirs := strings.Replace(emptyDrawing, "[]", "["+shape("theirs", "")+"]", 1)
	d.Storage.Replace(t, rekasTop+"/Plan.excalidraw", []byte(theirs))
	p.draw("mine", "")
	m := p.next("closed")
	if m.Why != "replaced" || !conflictName.MatchString(m.Copy) {
		t.Fatalf("told %+v", m)
	}
	holds(t, d, rekasTop+"/Plan.excalidraw", "theirs")
	holds(t, d, rekasTop+"/"+m.Copy, "mine")

	// In the trash it is closed too, and nothing is left where it was.
	p = draws(t, c, placeID, plan.ID)
	p.draw("mine", "")
	ok(t, "deleting", c.Do(t, http.MethodDelete, fmt.Sprintf("/api/places/%d/items/%d", placeID, plan.ID), nil))
	if m := p.next("closed"); m.Why != "gone" {
		t.Fatalf("told %+v", m)
	}
	if _, there := d.Storage.Get(t, rekasTop+"/Plan.excalidraw"); there {
		t.Fatal("it is back")
	}
}

func TestADamagedOrLargeDrawingIsRefusedAndTheDriveGoesOn(t *testing.T) {
	t.Parallel()
	d := harness.Start(t, reka)
	c := d.As(reka)
	placeID, _ := myFiles(t, d, reka)
	large := `{"type":"excalidraw","elements":[],"files":{"a":{"id":"a","dataURL":"` + strings.Repeat("A", 65<<20) + `"}}}`
	for name, f := range map[string]struct{ content, why string }{
		"Half.excalidraw":  {emptyDrawing[:40], "damaged"},
		"Photo.excalidraw": {"\x89PNG\r\n", "damaged"},
		"Deep.excalidraw":  {`{"type":"excalidraw","elements":` + strings.Repeat("[", 1_000_000), "damaged"},
		"Large.excalidraw": {large, "too-large"},
	} {
		it := uploadedInto(t, c, placeID, 0, name, []byte(f.content))
		if p := draws(t, c, placeID, it.ID); p.opened.Type != "closed" || p.opened.Why != f.why {
			t.Errorf("%s: told %+v", name, p.opened)
		}
	}
	doc := uploadedInto(t, c, placeID, 0, "Plan.txt", []byte(emptyDrawing))
	if res := c.Get(t, drawingPath(placeID, doc.ID)); res.Status != http.StatusConflict {
		t.Errorf("another kind of file: %d %s", res.Status, res.Body)
	}
	good := uploadedInto(t, c, placeID, 0, "Good.excalidraw", []byte(emptyDrawing))
	p := draws(t, c, placeID, good.ID)
	p.send(false, `{"type":"change","elements":[{]}`)
	if m := p.next("closed"); m.Why != "bad-message" {
		t.Errorf("told %+v", m)
	}
	p = draws(t, c, placeID, good.ID)
	p.draw("fine", "")
}

func TestDrawingsSwitchedOff(t *testing.T) {
	t.Parallel()
	d := harness.StartWith(t, harness.Options{Members: []harness.Member{reka}, Env: map[string]string{"DRIVE_DRAWINGS": "off"}})
	c := d.As(reka)
	placeID, _ := myFiles(t, d, reka)
	plan := uploadedInto(t, c, placeID, 0, "Plan.excalidraw", []byte(emptyDrawing))
	if res := c.Get(t, "/api/editors"); strings.Contains(string(res.Body), "drawings") {
		t.Fatalf("the editors: %s", res.Body)
	}
	if _, status := c.WebSocket(t, drawingPath(placeID, plan.ID)); status != http.StatusNotFound {
		t.Fatalf("a drawing: %d", status)
	}
	if res := c.Get(t, downloadPath(placeID, plan.ID)); string(res.Body) != emptyDrawing {
		t.Fatalf("a download: %d %s", res.Status, res.Body)
	}
}
