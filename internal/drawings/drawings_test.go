package drawings

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/neonjelly-co/superit-drive/internal/sessions"
	"github.com/neonjelly-co/superit-drive/internal/text"
)

// disk is a file on a storage that can fail, as the server's side of a room has it.
type disk struct {
	mu      sync.Mutex
	content []byte
	changed time.Time
	saves   int
	// fail is what the next saves answer, one each. unsure is one that stores the file and answers with an error.
	fail   []error
	unsure bool
	may    func(name string) bool
	savers []string
	panics bool
	// name is what the file is called when it was renamed, and gone says that it is in the trash.
	name string
	gone bool
	// beside are the copies saved beside the file, mayAdd who may put one there, and failBeside what the next ones end
	// with.
	beside     [][]byte
	mayAdd     func(name string) bool
	failBeside []error
	// slow is how long the storage takes over a save.
	slow time.Duration
}

func (d *disk) person(name string) Person {
	return Person{
		File:     "Plan.excalidraw",
		ID:       name,
		Outsider: strings.HasPrefix(name, "guest") || strings.HasPrefix(name, "visitor"),
		Visitor:  strings.HasPrefix(name, "visitor"),
		Name:     func(text.Lang) string { return strings.ToUpper(name) },
		Load: func(context.Context) (io.ReadCloser, time.Time, error) {
			d.mu.Lock()
			defer d.mu.Unlock()
			if d.may != nil && !d.may(name) {
				return nil, time.Time{}, ErrMayNot
			}
			return io.NopCloser(bytes.NewReader(d.content)), d.changed, nil
		},
		Save: func(_ context.Context, body io.Reader, size int64, unchanged time.Time) (time.Time, error) {
			time.Sleep(d.slow)
			d.mu.Lock()
			defer d.mu.Unlock()
			if d.panics {
				panic("a test")
			}
			if d.may != nil && !d.may(name) {
				return time.Time{}, ErrMayNot
			}
			b, err := io.ReadAll(body)
			if err != nil {
				return time.Time{}, err
			}
			if int64(len(b)) != size {
				return time.Time{}, fmt.Errorf("%d bytes came, not %d", len(b), size)
			}
			if len(d.fail) > 0 {
				err := d.fail[0]
				d.fail = d.fail[1:]
				return time.Time{}, err
			}
			if !unchanged.Equal(d.changed) {
				return time.Time{}, ErrChanged
			}
			d.content, d.changed = b, d.changed.Add(time.Second)
			d.saves++
			d.savers = append(d.savers, name)
			if d.unsure {
				d.unsure = false
				return time.Time{}, errors.New("no answer")
			}
			return d.changed, nil
		},
		Look: func(context.Context) (Seen, error) {
			d.mu.Lock()
			defer d.mu.Unlock()
			switch {
			case d.may != nil && !d.may(name):
				return Seen{}, ErrMayNot
			case d.gone:
				return Seen{}, ErrGone
			}
			return Seen{Name: cmp.Or(d.name, "Plan.excalidraw"), Changed: d.changed, Size: int64(len(d.content))}, nil
		},
		Beside: func(_ context.Context, body io.Reader, size int64, at time.Time) (string, error) {
			d.mu.Lock()
			defer d.mu.Unlock()
			if d.mayAdd != nil && !d.mayAdd(name) {
				return "", ErrMayNot
			}
			if len(d.failBeside) > 0 {
				err := d.failBeside[0]
				d.failBeside = d.failBeside[1:]
				return "", err
			}
			b, err := io.ReadAll(body)
			if err != nil || int64(len(b)) != size {
				return "", fmt.Errorf("%d bytes came, not %d: %w", len(b), size, err)
			}
			d.beside = append(d.beside, b)
			return "Plan (conflict " + at.UTC().Format("2006-01-02 15:04") + ").excalidraw", nil
		},
	}
}

// replace is something else writing the file.
func (d *disk) replace(content string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.content, d.changed = []byte(content), d.changed.Add(time.Hour)
}

func (d *disk) count() int { d.mu.Lock(); defer d.mu.Unlock(); return d.saves }

type file struct {
	Type     string           `json:"type"`
	Elements []map[string]any `json:"elements"`
	AppState map[string]any   `json:"appState"`
	Files    map[string]any   `json:"files"`
	More     any              `json:"more"`
}

func (d *disk) file(t *testing.T) file {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	var f file
	if err := json.Unmarshal(d.content, &f); err != nil {
		t.Fatalf("the file is not JSON: %v: %s", err, d.content)
	}
	return f
}

func (f file) ids() string {
	var ids []string
	for _, e := range f.Elements {
		ids = append(ids, e["id"].(string))
	}
	return strings.Join(ids, " ")
}

type frame struct {
	binary bool
	b      []byte
}

// browser is a person's side of a connection.
type browser struct {
	t       *testing.T
	in      chan frame // to the Drive
	out     chan frame // from it
	gone    chan struct{}
	left    sync.Once
	ended   chan struct{}
	session *Session
	// slow is set for one whose got the test sends itself.
	slow bool
}

func (b *browser) Read(ctx context.Context) (bool, io.Reader, error) {
	select {
	case f := <-b.in:
		return f.binary, bytes.NewReader(f.b), nil
	case <-b.gone:
	case <-ctx.Done():
	}
	return false, nil, io.ErrUnexpectedEOF
}

func (b *browser) Write(ctx context.Context, binary bool, write func(io.Writer) error) error {
	var to bytes.Buffer
	if err := write(&to); err != nil {
		return err
	}
	select {
	case b.out <- frame{binary, to.Bytes()}:
		return nil
	case <-b.gone:
	case <-ctx.Done():
	}
	return io.ErrClosedPipe
}

func (b *browser) Ping(context.Context) error { return nil }
func (b *browser) Close(Reason)               { b.leave() }
func (b *browser) leave()                     { b.left.Do(func() { close(b.gone) }) }

func (b *browser) send(format string, args ...any) {
	b.in <- frame{false, fmt.Appendf(nil, format, args...)}
}

// got tells the Drive that a message has been dealt with, as the page does.
func (b *browser) got(what string) {
	go func() {
		select {
		case b.in <- frame{false, []byte(`{"type":"got","of":"` + what + `"}`)}:
		case <-b.gone:
		}
	}()
}

type message struct {
	Type     string           `json:"type"`
	May      string           `json:"may"`
	Why      string           `json:"why"`
	Name     string           `json:"name"`
	Line     string           `json:"line"`
	Copy     string           `json:"copy"`
	CopyWhy  string           `json:"copyWhy"`
	State    string           `json:"state"`
	N        int64            `json:"n"`
	Refused  []refusal        `json:"refused"`
	Images   []string         `json:"images"`
	Elements []map[string]any `json:"elements"`
	AppState map[string]any   `json:"appState"`
	You      int64            `json:"you"`
	ID       int64            `json:"id"`
	Yes      bool             `json:"yes"`
	X        *float64         `json:"x"`
	Width    float64          `json:"width"`
	Height   float64          `json:"height"`
	People   []personOut      `json:"people"`
	Pointers []struct {
		ID       int64
		X, Y     *float64
		Tool     string
		Down     bool
		Selected []string
	} `json:"pointers"`
	image []byte
}

func read(t *testing.T, f frame) message {
	t.Helper()
	if f.binary {
		return message{Type: "bytes", image: f.b}
	}
	var m message
	if err := json.Unmarshal(f.b, &m); err != nil {
		t.Fatalf("not JSON: %v: %s", err, f.b)
	}
	return m
}

// next is the next message of one of the types given ("bytes": an image); others are passed over.
func (b *browser) next(types ...string) message {
	b.t.Helper()
	deadline := time.After(10 * time.Minute)
	for {
		select {
		case f := <-b.out:
			m := read(b.t, f)
			switch {
			case b.slow:
			case m.Type == "open", m.Type == "change":
				b.got("change")
			case m.Type == "pointers":
				b.got("pointers")
			case m.Type == "view":
				b.got("view")
			}
			for _, want := range types {
				if m.Type == want {
					return m
				}
			}
		case <-deadline:
			b.t.Fatalf("no message %v came", types)
		}
	}
}

// world is rooms with one drawing on a disk.
type world struct {
	t     *testing.T
	rooms *Rooms
	disk  *disk
}

const empty = `{"type":"excalidraw","version":2,"source":"x","elements":[],"appState":{},"files":{}}`

func newWorld(t *testing.T, content string, change func(*Limits)) *world {
	lim := DefaultLimits
	if change != nil {
		change(&lim)
	}
	rooms, err := New(t.TempDir()+"/drawings", lim, DefaultTiming, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	return &world{t: t, rooms: rooms, disk: &disk{content: []byte(content), changed: time.Unix(1_700_000_000, 0)}}
}

func (w *world) open(name string, may sessions.May) *browser {
	return w.openAt(2, w.disk, name, may)
}

// openAt opens the drawing item, which is on a disk of its own.
func (w *world) openAt(item int64, disk *disk, name string, may sessions.May) *browser {
	b := &browser{t: w.t, in: make(chan frame), out: make(chan frame, 1000), gone: make(chan struct{}), ended: make(chan struct{})}
	b.session = w.rooms.Session(disk.person(name), b)
	go func() {
		defer close(b.ended)
		b.session.Run(context.Background(), Key{1, item}, may)
	}()
	return b
}

func (b *browser) close() {
	b.leave()
	<-b.ended
}

func el(id, index string, version, nonce int, more string) string {
	return fmt.Sprintf(`{"id":%q,"type":"rectangle","x":1,"y":2.5,"width":10,"height":20,"index":%q,"version":%d,"versionNonce":%d%s}`, id, index, version, nonce, more)
}

// inTime runs a test with a clock of its own, in which waiting takes no time.
func inTime(t *testing.T, test func(t *testing.T)) {
	synctest.Test(t, func(t *testing.T) { test(t) })
}

func TestADrawingIsPutTogetherAndSaved(t *testing.T) {
	inTime(t, func(t *testing.T) {
		w := newWorld(t, `{
			"type": "excalidraw", "version": 2, "source": "https://excalidraw.com", "more": {"kept": [1, 2]},
			"elements": [`+el("a", "a0", 3, 5, `, "strange": {"é": "\u00e9"}`)+`, `+el("b", "a1", 1, 1, "")+`],
			"appState": {"viewBackgroundColor": "#ffffff", "theirs": true}, "files": {}}`, nil)
		reka, bence := w.open("reka", sessions.Change), w.open("bence", sessions.Change)
		if o := reka.next("open"); len(o.Elements) != 2 || o.May != "change" || o.AppState["viewBackgroundColor"] != "#ffffff" || o.AppState["theirs"] != nil {
			t.Fatalf("opened as %+v", o)
		}
		bence.next("open")

		// b newer, c new and between the two, a older, and a setting.
		reka.send(`{"type":"change","n":1,"elements":[%s,%s,%s],"appState":{"viewBackgroundColor":"#ffc9c9","theirs":false}}`,
			el("b", "a1", 2, 9, `,"isDeleted":false`), el("c", "a0V", 1, 1, ""), el("a", "a0", 2, 1, `,"strange":"lost"`))
		if m := reka.next("taken"); m.N != 1 || len(m.Refused) != 0 {
			t.Fatalf("taken as %+v", m)
		}
		if m := reka.next("change"); len(m.Elements) != 1 || m.Elements[0]["version"] != 3.0 {
			t.Fatalf("the newer copy did not come back: %+v", m)
		}
		if m := bence.next("change"); len(m.Elements) != 2 || m.Elements[0]["id"] != "c" || m.AppState["viewBackgroundColor"] != "#ffc9c9" {
			t.Fatalf("passed on as %+v", m)
		}
		// The same version: the lower nonce stands, whoever comes first.
		bence.send(`{"type":"change","n":1,"elements":[%s]}`, el("b", "a1", 2, 10, `,"by":"bence"`))
		if m := bence.next("change"); m.Elements[0]["versionNonce"] != 9.0 {
			t.Fatalf("the lower nonce did not stand: %+v", m)
		}
		bence.send(`{"type":"change","n":2,"elements":[%s]}`, el("b", "a1", 2, 8, `,"by":"bence"`))
		if m := reka.next("change"); m.Elements[0]["by"] != "bence" {
			t.Fatalf("the lower nonce did not stand: %+v", m)
		}
		bence.send(`{"type":"change","n":3,"elements":[%s]}`, el("c", "a0V", 2, 8, `,"isDeleted":true`))
		bence.next("taken")

		reka.close()
		bence.close()
		w.rooms.running.Wait() // the last one to leave has it saved at once
		f := w.disk.file(t)
		if f.ids() != "a b" || f.Elements[0]["strange"].(map[string]any)["é"] != "é" || f.Elements[1]["by"] != "bence" ||
			f.AppState["theirs"] != true || f.AppState["viewBackgroundColor"] != "#ffc9c9" || f.More == nil || f.Type != "excalidraw" {
			t.Fatalf("saved as %+v", f)
		}
		if w.disk.count() != 1 || len(w.rooms.open) != 0 || w.rooms.memory != 0 {
			t.Fatalf("%d saves, %d rooms, %d bytes", w.disk.count(), len(w.rooms.open), w.rooms.memory)
		}
	})
}

func TestADrawingOnlyLookedAtIsNotWritten(t *testing.T) {
	inTime(t, func(t *testing.T) {
		w := newWorld(t, empty, nil)
		b := w.open("reka", sessions.Change)
		b.next("open")
		time.Sleep(time.Hour)
		b.close()
		w.rooms.running.Wait()
		if w.disk.count() != 0 {
			t.Fatal("it was saved")
		}
	})
}

func TestWhenADrawingIsSaved(t *testing.T) {
	inTime(t, func(t *testing.T) {
		w := newWorld(t, empty, nil)
		b := w.open("reka", sessions.Change)
		b.next("open")
		b.next("save")
		start := time.Now()
		draw := func(version int) {
			b.send(`{"type":"change","n":%d,"elements":[%s]}`, version, el("a", "a0", version, 1, ""))
		}
		draw(1)
		if m := b.next("save"); m.State != "waiting" {
			t.Fatalf("told %+v", m)
		}
		for w.disk.count() == 0 {
			time.Sleep(100 * time.Millisecond)
		}
		if took := time.Since(start); took < 10*time.Second || took > 11*time.Second {
			t.Fatalf("saved %v after the last change", took)
		}
		if m := b.next("save"); m.State != "saved" {
			t.Fatalf("told %+v", m)
		}
		// Changing without a stop does not put it off for ever.
		start = time.Now()
		for v := 2; w.disk.count() == 1; v++ {
			draw(v)
			time.Sleep(time.Second)
		}
		if took := time.Since(start); took < 59*time.Second || took > 62*time.Second {
			t.Fatalf("saved %v after the first change", took)
		}
		b.close()
		w.rooms.running.Wait()
	})
}

func TestASaveThatFailsIsTriedAgain(t *testing.T) {
	inTime(t, func(t *testing.T) {
		w := newWorld(t, empty, nil)
		w.disk.fail = []error{ErrFull, errors.New("no answer"), ErrBusy}
		b := w.open("reka", sessions.Change)
		b.next("open")
		b.send(`{"type":"change","n":1,"elements":[%s]}`, el("a", "a0", 1, 1, ""))
		for _, want := range []string{"full", "storage", "busy"} {
			for {
				m := b.next("save")
				if m.State == "failed" {
					if m.Why != want {
						t.Fatalf("told %+v, not %s", m, want)
					}
					break
				}
			}
		}
		b.close() // also when nobody is left to see it
		w.rooms.running.Wait()
		if w.disk.file(t).ids() != "a" {
			t.Fatal("not saved")
		}
	})
}

func TestASaveWithoutAnAnswerIsNotTakenForSomeoneElses(t *testing.T) {
	inTime(t, func(t *testing.T) {
		w := newWorld(t, empty, nil)
		w.disk.unsure = true
		b := w.open("reka", sessions.Change)
		b.next("open")
		b.send(`{"type":"change","n":1,"elements":[%s]}`, el("a", "a0", 1, 1, ""))
		time.Sleep(11 * time.Second) // it is there, but nobody said so
		b.send(`{"type":"change","n":2,"elements":[%s]}`, el("b", "a1", 1, 1, ""))
		for b.next("taken").N != 2 {
		}
		b.close()
		w.rooms.running.Wait()
		if w.disk.file(t).ids() != "a b" || w.disk.count() != 2 {
			t.Fatalf("%d saves, of %s", w.disk.count(), w.disk.file(t).ids())
		}
	})
}

func TestAViewerChangesNothing(t *testing.T) {
	inTime(t, func(t *testing.T) {
		w := newWorld(t, empty, nil)
		reka, vera := w.open("reka", sessions.Change), w.open("vera", sessions.View)
		reka.next("open")
		if m := vera.next("open"); m.May != "view" {
			t.Fatalf("opened as %+v", m)
		}
		vera.send(`{"type":"change","n":1,"elements":[%s],"appState":{"viewBackgroundColor":"#000000"}}`, el("v", "a0", 1, 1, ""))
		if m := vera.next("taken"); fmt.Sprint(m.Refused) != "[{v view} { view}]" {
			t.Fatalf("taken as %+v", m)
		}
		vera.in <- frame{true, []byte(picture("f1", 10))}
		vera.next("image")
		reka.send(`{"type":"change","n":1,"elements":[%s]}`, el("a", "a0", 1, 1, ""))
		if m := vera.next("change"); m.Elements[0]["id"] != "a" {
			t.Fatalf("a viewer sees %+v", m)
		}
		// An editor who becomes a viewer goes on watching; whoever loses all access is out.
		reka.session.Lost(sessions.View)
		if m := reka.next("may"); m.May != "view" {
			t.Fatalf("told %+v", m)
		}
		// What was on its way then is refused, and they are told; what had been taken before is not.
		reka.send(`{"type":"change","n":2,"elements":[%s,%s]}`, el("a", "a0", 1, 1, ""), el("late", "a1", 1, 1, ""))
		if m := reka.next("taken"); m.N != 2 || fmt.Sprint(m.Refused) != "[{late view}]" {
			t.Fatalf("taken as %+v", m)
		}
		vera.session.Lost(sessions.Nothing)
		if m := vera.next("closed"); m.Why != string(NoAccess) {
			t.Fatalf("told %+v", m)
		}
		<-vera.ended
		reka.close()
		w.rooms.running.Wait()
		if f := w.disk.file(t); f.ids() != "a" || len(f.AppState) != 0 || len(f.Files) != 0 {
			t.Fatalf("saved as %+v", f)
		}
	})
}

func TestADrawingIsSavedAsWhoeverStillMay(t *testing.T) {
	inTime(t, func(t *testing.T) {
		w := newWorld(t, empty, nil)
		w.disk.may = func(name string) bool { return name != "bence" }
		reka := w.open("reka", sessions.Change)
		reka.next("open")
		w.disk.may = nil
		bence := w.open("bence", sessions.Change)
		bence.next("open")
		reka.send(`{"type":"change","n":1,"elements":[%s]}`, el("a", "a0", 1, 1, ""))
		bence.next("change")
		bence.send(`{"type":"change","n":1,"elements":[%s]}`, el("b", "a1", 1, 1, ""))
		bence.next("taken")
		w.disk.mu.Lock()
		w.disk.may = func(name string) bool { return name != "bence" }
		w.disk.mu.Unlock()
		reka.close()
		bence.close()
		w.rooms.running.Wait()
		if f := w.disk.file(t); f.ids() != "a b" || strings.Join(w.disk.savers, " ") != "reka" {
			t.Fatalf("saved %s as %v", f.ids(), w.disk.savers)
		}
	})
}

func picture(id string, size int) string {
	return fmt.Sprintf(`{"id":%q,"mimeType":"image/png","dataURL":"data:image/png;base64,%s","created":1,"odd":{"kept":1}}`, id, strings.Repeat("A", size))
}

func TestImagesAreKeptOnDiskAndSavedWithTheDrawing(t *testing.T) {
	inTime(t, func(t *testing.T) {
		old := fmt.Sprintf(`{"type":"excalidraw","elements":[%s],"files":{"old":%s,"far":{"id":"far","mimeType":"image/png","dataURL":"https://elsewhere.example/x.png"}}}`,
			el("p", "a0", 1, 1, `,"fileId":"old"`), picture("old", 100_000))
		w := newWorld(t, old, nil)
		reka, bence := w.open("reka", sessions.Change), w.open("bence", sessions.Change)
		if o := reka.next("open"); len(o.Images) != 2 {
			t.Fatalf("the Drive has %v", o.Images)
		}
		bence.next("open")
		reka.send(`{"type":"want","images":["far","old","new"]}`)
		if m := reka.next("bytes"); string(m.image) != picture("old", 100_000) {
			t.Fatalf("%d bytes came, starting %.60s", len(m.image), m.image)
		}
		bence.in <- frame{true, []byte(picture("new", 50_000))}
		if m := bence.next("image"); m.Why != "" {
			t.Fatalf("not taken: %+v", m)
		}
		if m := reka.next("bytes"); string(m.image) != picture("new", 50_000) {
			t.Fatal("whoever waits for an image gets it when it comes")
		}
		bence.in <- frame{true, []byte(picture("unused", 10))}
		bence.next("image")
		bence.in <- frame{true, []byte(`{"id":"x","mimeType":"text/html","dataURL":"data:text/html,x"}`)}
		if m := bence.next("image"); m.Why != whyInvalid {
			t.Fatalf("answered %+v", m)
		}
		bence.in <- frame{true, []byte(picture("huge", int(DefaultLimits.Image)))}
		if m := bence.next("image"); m.Why != whyFull {
			t.Fatalf("answered %+v", m)
		}
		bence.send(`{"type":"change","n":1,"elements":[%s]}`, el("q", "a1", 1, 1, `,"fileId":"new"`))
		bence.next("taken")
		reka.close()
		bence.close()
		w.rooms.running.Wait()
		f := w.disk.file(t)
		if len(f.Files) != 2 || f.Files["old"] == nil || f.Files["new"].(map[string]any)["odd"] == nil {
			t.Fatalf("saved with %d images", len(f.Files))
		}
		if left, _ := os.ReadDir(w.rooms.dir); len(left) != 0 || w.rooms.disk != 0 {
			t.Fatalf("%d files are left, %d bytes", len(left), w.rooms.disk)
		}
	})
}

// The proxy in front of the Drive closes every connection at once when its settings change. Everyone comes back by
// themselves, at any moment of the save that was begun when the last one had gone: nothing is lost, and nobody is told
// that the file is another one than theirs.
func TestEveryoneIsCutOffAtOnceAndComesBack(t *testing.T) {
	for _, after := range []time.Duration{0, time.Second, 3 * time.Second, 3*time.Second + time.Nanosecond, 10 * time.Second} {
		inTime(t, func(t *testing.T) {
			w := newWorld(t, empty, nil)
			w.disk.slow = 3 * time.Second
			names := []string{"reka", "bence", "cili"}
			var there []*browser
			for _, name := range names {
				there = append(there, w.open(name, sessions.Change))
			}
			// Whoever comes at the very moment the room ends is told that it restarts, and their page comes again.
			opened := func(i int) message {
				for tries := 0; ; tries++ {
					if m := there[i].next("open", "closed"); m.Type == "open" || m.Why != string(Restarting) || tries == 5 {
						return m
					}
					<-there[i].ended
					time.Sleep(time.Millisecond)
					there[i] = w.open(names[i], sessions.Change)
				}
			}
			for round := range 5 {
				for i := range there {
					opened(i)
					b := there[i]
					b.send(`{"type":"change","n":1,"elements":[%s]}`, el(names[i], fmt.Sprintf("a%d", i), round+1, 1, ""))
					b.next("taken")
				}
				for _, b := range there {
					b.leave()
				}
				time.Sleep(after)
				for i, name := range names {
					there[i] = w.open(name, sessions.Change)
				}
			}
			for i := range there {
				m := opened(i)
				b := there[i]
				if m.Type != "open" || len(m.Elements) != 3 {
					t.Fatalf("back after %v: %+v", after, m)
				}
				for _, e := range m.Elements {
					if e["version"] != 5.0 {
						t.Errorf("back after %v: %v is of version %v", after, e["id"], e["version"])
					}
				}
				b.close()
			}
			w.rooms.running.Wait()
			if ids := w.disk.file(t).ids(); ids != "reka bence cili" {
				t.Fatalf("back after %v: saved %s", after, ids)
			}
		})
	}
}

func TestTheDriveStopping(t *testing.T) {
	inTime(t, func(t *testing.T) {
		w := newWorld(t, empty, nil)
		w.disk.fail = []error{errors.New("no answer")}
		b := w.open("reka", sessions.Change)
		b.next("open")
		b.send(`{"type":"change","n":1,"elements":[%s]}`, el("a", "a0", 1, 1, ""))
		b.next("taken")
		ctx, cancel := context.WithTimeout(context.Background(), 7*time.Second)
		defer cancel()
		start := time.Now()
		w.rooms.Close(ctx)
		if took := time.Since(start); took > 2*time.Second {
			t.Fatalf("it took %v", took)
		}
		if m := b.next("closed"); m.Why != string(Restarting) {
			t.Fatalf("told %+v", m)
		}
		if w.disk.file(t).ids() != "a" {
			t.Fatal("not saved")
		}
		late := w.open("bence", sessions.Change)
		if m := late.next("closed"); m.Why != string(Restarting) {
			t.Fatalf("told %+v", m)
		}
		<-late.ended
		<-b.ended
	})
}

func TestTheDriveStoppingWithAStorageThatIsAway(t *testing.T) {
	inTime(t, func(t *testing.T) {
		w := newWorld(t, empty, nil)
		for range 100 {
			w.disk.fail = append(w.disk.fail, errors.New("no answer"))
		}
		b := w.open("reka", sessions.Change)
		b.next("open")
		b.send(`{"type":"change","n":1,"elements":[%s]}`, el("a", "a0", 1, 1, ""))
		b.next("taken")
		ctx, cancel := context.WithTimeout(context.Background(), 7*time.Second)
		defer cancel()
		start := time.Now()
		w.rooms.Close(ctx)
		if took := time.Since(start); took > 8*time.Second {
			t.Fatalf("it took %v", took)
		}
		<-b.ended
	})
}

func TestSomethingWrongInOneRoom(t *testing.T) {
	inTime(t, func(t *testing.T) {
		w := newWorld(t, empty, nil)
		b := w.open("reka", sessions.Change)
		b.next("open")
		b.send(`{"type":"change","n":1,"elements":[%s]}`, el("a", "a0", 1, 1, ""))
		w.disk.mu.Lock()
		w.disk.panics = true
		w.disk.mu.Unlock()
		if m := b.next("closed"); m.Why != string(Broken) {
			t.Fatalf("told %+v", m)
		}
		<-b.ended
		w.rooms.running.Wait()
		w.disk.panics = false
		again := w.open("reka", sessions.Change)
		again.next("open")
		again.close()
		w.rooms.running.Wait()
	})
}

func TestFilesThatDoNotOpen(t *testing.T) {
	deep := strings.Repeat("[", 5000) + strings.Repeat("]", 5000)
	small := func(l *Limits) { l.File, l.Memory, l.Elements = 20_000, 4_000, 5 }
	many := strings.TrimSuffix(strings.Repeat(el("", "", 1, 1, "")+",", 6), ",")
	for name, c := range map[string]struct {
		content string
		why     Reason
	}{
		"nothing":           {"", Damaged},
		"a part":            {empty[:60], Damaged},
		"more after it":     {empty + "x", Damaged},
		"another thing":     {`{"type":"excalidrawlib","elements":[]}`, Damaged},
		"no elements":       {`{"type":"excalidraw"}`, Damaged},
		"an odd element":    {`{"type":"excalidraw","elements":[null]}`, Damaged},
		"an odd version":    {`{"type":"excalidraw","elements":[{"id":"a","version":"x"}]}`, Damaged},
		"deep":              {`{"type":"excalidraw","elements":[],"x":` + deep + `}`, Damaged},
		"a control":         {"{\"type\":\"excalidraw\",\"elements\":[],\"x\":\"\n\"}", Damaged},
		"too long":          {`{"type":"excalidraw","elements":[],"files":{"a":` + picture("a", 20_000) + `}}`, Large},
		"too many elements": {`{"type":"excalidraw","elements":[` + many + `]}`, Large},
		"too much of one":   {`{"type":"excalidraw","elements":[{"id":"` + strings.Repeat("a", 5000) + `"}]}`, Large},
	} {
		t.Run(name, func(t *testing.T) {
			inTime(t, func(t *testing.T) {
				w := newWorld(t, c.content, small)
				b := w.open("reka", sessions.Change)
				if m := b.next("closed", "open"); m.Why != string(c.why) {
					t.Fatalf("told %+v", m)
				}
				<-b.ended
				w.rooms.running.Wait()
				if left, _ := os.ReadDir(w.rooms.dir); len(left) != 0 {
					t.Fatalf("%d files are left", len(left))
				}
			})
		})
	}
}

func TestFilesPutRightAsTheyOpen(t *testing.T) {
	inTime(t, func(t *testing.T) {
		// Without ids, with one twice, and with no order: each gets its own, in the order they are in.
		w := newWorld(t, `{"type":"excalidraw","elements":[{"type":"line"},`+el("a", "a5", 1, 1, "")+`,`+el("a", "a3", 1, 1, "")+`],"appState":null,"files":null}`, nil)
		b := w.open("reka", sessions.Change)
		o := b.next("open")
		ids := map[any]bool{}
		for i, e := range o.Elements {
			ids[e["id"]] = true
			if want := []string{"a0", "a1", "a2"}[i]; e["index"] != want {
				t.Errorf("element %d is at %v", i, e["index"])
			}
		}
		if len(ids) != 3 || o.Elements[0]["type"] != "line" || o.Elements[1]["id"] != "a" {
			t.Fatalf("opened as %+v", o.Elements)
		}
		b.close()
		w.rooms.running.Wait()
	})
}

func TestWhatABrowserMaySend(t *testing.T) {
	inTime(t, func(t *testing.T) {
		w := newWorld(t, empty, func(l *Limits) { l.Elements, l.Memory = 3, 20_000 })
		b := w.open("reka", sessions.Change)
		b.next("open")
		n := 0
		for _, c := range []struct{ element, why string }{
			{el("ok", "a0", 1, 1, `,"link":"https://example.com/?q=javascript:1"`), ""},
			{el("", "a0", 1, 1, ""), whyInvalid},
			{el("i", "", 1, 1, ""), whyInvalid},
			{el("i", "a", 1, 1, ""), whyInvalid},
			{el("i", "a00", 1, 1, ""), whyInvalid},
			{el("i", "é", 1, 1, ""), whyInvalid},
			{el("v", "a0", 0, 1, ""), whyInvalid},
			{el("l", "a0", 1, 1, `,"link":" java\nscript:alert(1)"`), whyInvalid},
			{el("l", "a0", 1, 1, `,"link":"javascript:alert(1)","LINK":"https://example.com"`), whyInvalid},
			{el("l", "a0", 1, 1, `,"link":"data:text/html,x"`), whyInvalid},
			{el("t", "a0", 1, 1, `,"type":"iframe"`), whyInvalid},
			{el("x", "a0", 1, 1, `,"x":"1"`), whyInvalid},
			{el("x", "a0", 1, 1, `,"width":null`), whyInvalid},
			{el("e", "a1", 1, 1, `,"type":"embeddable","link":"https://example.com"`), ""},
			{el("big", "a2", 1, 1, `,"text":"`+strings.Repeat("x", 20_000)+`"`), whyFull},
			{el("third", "a2", 1, 1, ""), ""},
			{el("fourth", "a3", 1, 1, ""), whyFull},
		} {
			n++
			b.send(`{"type":"change","n":%d,"elements":[%s]}`, n, c.element)
			m := b.next("taken")
			why := ""
			if len(m.Refused) == 1 {
				why = m.Refused[0].Why
			}
			if m.N != int64(n) || why != c.why {
				t.Errorf("%.120s: %+v", c.element, m)
			}
		}
		b.send(`{"type":"later","x":{"x":1}}`) // a type and a field it does not know
		b.close()
		w.rooms.running.Wait()
		if ids := w.disk.file(t).ids(); ids != "ok e third" {
			t.Fatalf("saved %s", ids)
		}

		for _, bad := range []string{"", "x", "[]", `{"type":"change"`, `{"a":` + strings.Repeat("[", 1000), `{"type":"change","elements":[1]}`,
			`{"type":"change","n":1,"pad":"` + strings.Repeat("x", DefaultLimits.Message) + `"}`} {
			b := w.open("reka", sessions.Change)
			b.next("open")
			b.in <- frame{false, []byte(bad)}
			if m := b.next("closed"); m.Why != string(BadMessage) {
				t.Fatalf("%.40s: told %+v", bad, m)
			}
			<-b.ended
		}
		w.rooms.running.Wait()
	})
}

func TestWhoeverSendsTooFastWaits(t *testing.T) {
	inTime(t, func(t *testing.T) {
		w := newWorld(t, empty, nil)
		b := w.open("reka", sessions.Change)
		b.next("open")
		start := time.Now()
		for range 6000 {
			b.send(`{"type":"none"}`)
		}
		if took := time.Since(start); took < 18*time.Second || took > 22*time.Second {
			t.Fatalf("6000 messages were read in %v", took)
		}
		b.close()
		w.rooms.running.Wait()
	})
}

func TestRoomsAreBounded(t *testing.T) {
	inTime(t, func(t *testing.T) {
		w := newWorld(t, empty, func(l *Limits) { l.Rooms = 0 })
		b := w.open("reka", sessions.Change)
		if m := b.next("closed"); m.Why != string(Busy) {
			t.Fatalf("told %+v", m)
		}
		<-b.ended
		w = newWorld(t, `{"type":"excalidraw","elements":[`+el("a", "a0", 1, 1, "")+`]}`, func(l *Limits) { l.AllMemory = 100 })
		b = w.open("reka", sessions.Change)
		if m := b.next("closed"); m.Why != string(Busy) {
			t.Fatalf("told %+v", m)
		}
		<-b.ended
		w = newWorld(t, empty, func(l *Limits) { l.People = 1 })
		b = w.open("reka", sessions.Change)
		b.next("open")
		other := w.open("bence", sessions.Change)
		if m := other.next("closed"); m.Why != string(Busy) {
			t.Fatalf("told %+v", m)
		}
		<-other.ended
		b.close()
		w.rooms.running.Wait() // while it closes nobody gets in: a page tries again
		b = w.open("bence", sessions.Change)
		b.next("open")
		b.close()
		w.rooms.running.Wait()
	})
}

func TestIndices(t *testing.T) {
	last := "a0"
	for range 100_000 {
		next := nextWhole(last)
		if next <= last || !validIndex(next) {
			t.Fatalf("%q after %q", next, last)
		}
		last = next
	}
	for index, ok := range map[string]bool{"a0": true, "Zz": true, "a0V": true, "b00": true, "b0": false, "a0V0": false, "0": false,
		"A" + strings.Repeat("0", 26): false, "a!": false} {
		if validIndex(index) != ok {
			t.Errorf("%q: %v", index, !ok)
		}
	}
}

// Whatever comes, a value the scanner takes is one encoding/json takes, and the same.
func FuzzScanner(f *testing.F) {
	for _, s := range []string{empty, `[1, -2.5e+10, true,false,null]`, `"\u00e9\n\\"`, `{"a" : {"b":[ ] } }`, `[1,]`, `{"a":1,}`, `nul`, `01`, `"\x"`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		var out bytes.Buffer
		s := newScanner(strings.NewReader(in))
		err := s.value(&out)
		if err == nil {
			err = s.end()
		}
		if (err == nil) != json.Valid([]byte(in)) && !strings.Contains(fmt.Sprint(err), "deep") && !strings.Contains(fmt.Sprint(err), "too long") {
			t.Fatalf("%q: %v", in, err)
		}
		if err != nil {
			return
		}
		var want bytes.Buffer
		if json.Compact(&want, []byte(in)) != nil || want.String() != out.String() {
			t.Fatalf("%q was copied as %q", in, out.String())
		}
	})
}
