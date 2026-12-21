package drawings

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/neonjelly-co/superit-drive/internal/sessions"
)

// How changes of several people come together: the rule itself, the same as Excalidraw's; the order; what was deleted;
// and that everyone ends with the same drawing.

// short is an element of testdata/merge.json: [id, index, version, versionNonce, isDeleted, x].
type shortElement [6]any

func (s shortElement) String() string {
	return fmt.Sprintf(`{"id":%q,"type":"rectangle","index":%q,"version":%v,"versionNonce":%v,"isDeleted":%v,"x":%v,"y":0,"width":1,"height":1}`,
		s[0], s[1], s[2], s[3], s[4], s[5])
}

func list(of []shortElement) string {
	parts := make([]string, len(of))
	for i, e := range of {
		parts[i] = e.String()
	}
	return strings.Join(parts, ",")
}

func TestTheRuleIsExcalidraws(t *testing.T) {
	b, err := os.ReadFile("testdata/merge.json")
	if err != nil {
		t.Fatal(err)
	}
	var shared struct {
		Cases []struct {
			Name               string
			Here, Comes, Stays []shortElement
		}
	}
	if err := json.Unmarshal(b, &shared); err != nil || len(shared.Cases) == 0 {
		t.Fatalf("%d cases: %v", len(shared.Cases), err)
	}
	for _, c := range shared.Cases {
		t.Run(c.Name, func(t *testing.T) {
			inTime(t, func(t *testing.T) {
				w := newWorld(t, `{"type":"excalidraw","elements":[`+list(c.Here)+`]}`, nil)
				reka := w.open("reka", sessions.Change)
				reka.next("open")
				reka.send(`{"type":"change","n":1,"elements":[%s]}`, list(c.Comes))
				if m := reka.next("taken"); len(m.Refused) != 0 {
					t.Fatalf("refused %v", m.Refused)
				}
				bence := w.open("bence", sessions.View)
				var got []string
				for _, e := range bence.next("open").Elements {
					got = append(got, fmt.Sprint(shortElement{e["id"], e["index"], e["version"], e["versionNonce"], e["isDeleted"], e["x"]}))
				}
				var want []string
				for _, e := range c.Stays {
					want = append(want, e.String())
				}
				if !slices.Equal(got, want) {
					t.Errorf("got  %s\nwant %s", strings.Join(got, "\n     "), strings.Join(want, "\n     "))
				}
				reka.close()
				bence.close()
				w.rooms.running.Wait()
			})
		})
	}
}

func TestAnIndexBetween(t *testing.T) {
	// As the package makes them.
	for _, c := range [][3]string{{"a0", "", "a1"}, {"a0", "a1", "a0V"}, {"a0", "a0V", "a0G"}, {"a0V", "a1", "a0l"}, {"a0", "a2", "a1"},
		{"a0", "a01", "a00V"}, {"a0z", "a1", "a0zV"}, {"az", "", "b00"}, {"az", "b00", "azV"}, {"Zz", "a1", "a0"}, {"Zz", "a0", "ZzV"},
		{"a1V", "a1W", "a1VV"}, {"Yzz", "", "Z0"}, {"z" + strings.Repeat("z", 26), "", "z" + strings.Repeat("z", 26) + "V"}} {
		if got := between(c[0], c[1]); got != c[2] {
			t.Errorf("between %q and %q: %q, not %q", c[0], c[1], got, c[2])
		}
	}
	at := []string{"a0", "a1"}
	for range 20_000 {
		i := rand.IntN(len(at))
		after := ""
		if i+1 < len(at) {
			after = at[i+1]
		}
		index := between(at[i], after)
		if len(index) > 100 {
			continue
		}
		if !validIndex(index) || index <= at[i] || after != "" && index >= after {
			t.Fatalf("%q between %q and %q", index, at[i], after)
		}
		at = slices.Insert(at, i+1, index)
	}
}

func TestShapesDrawnAtTheSamePlaceInTheOrder(t *testing.T) {
	inTime(t, func(t *testing.T) {
		w := newWorld(t, `{"type":"excalidraw","elements":[`+el("a", "a0", 1, 1, "")+","+el("z", "a1", 1, 1, "")+`]}`, nil)
		reka, bence := w.open("reka", sessions.Change), w.open("bence", sessions.Change)
		reka.next("open")
		bence.next("open")
		reka.send(`{"type":"change","n":1,"elements":[%s]}`, el("r", "a0V", 5, 7, ""))
		reka.next("taken")
		// Bence's page did not know of it when it drew two, of which one has the same index.
		bence.send(`{"type":"change","n":1,"elements":[%s,%s]}`, el("b", "a0V", 3, 9, `,"kept":true`), el("c", "a0l", 1, 1, ""))
		bence.next("taken")
		var b map[string]any
		for b == nil {
			for _, e := range bence.next("change").Elements { // the sender is told too
				if e["id"] == "b" {
					b = e
				}
			}
		}
		// Between a0V and a0l, and a version up, but one that anybody's own change of that version stands against.
		if b["index"] != "a0d" || b["version"] != 4.0 || b["versionNonce"] != float64(lateNonce) || b["kept"] != true {
			t.Fatalf("settled as %+v", b)
		}
		// He drew on meanwhile: his own stands, and is settled again.
		bence.send(`{"type":"change","n":2,"elements":[%s]}`, el("b", "a0V", 4, 9, `,"kept":"yes"`))
		if m := bence.next("change"); len(m.Elements) != 1 || m.Elements[0]["version"] != 5.0 || m.Elements[0]["kept"] != "yes" {
			t.Fatalf("settled as %+v", m.Elements)
		}
		reka.close()
		bence.close()
		w.rooms.running.Wait()
		seen := map[any]bool{}
		for _, e := range w.disk.file(t).Elements {
			if seen[e["index"]] {
				t.Errorf("%v twice", e["index"])
			}
			seen[e["index"]] = true
		}
		if ids := w.disk.file(t).ids(); ids != "a r b c z" {
			t.Fatalf("saved %s", ids)
		}
	})
}

// A room forgets what was deleted when there is no space for more, but nothing that the file still has or somebody has
// not been told of.
func TestWhatWasDeletedMakesSpace(t *testing.T) {
	inTime(t, func(t *testing.T) {
		w := newWorld(t, empty, func(l *Limits) { l.Elements = 3 })
		reka, slow := w.open("reka", sessions.Change), w.open("bence", sessions.View)
		slow.slow = true
		reka.next("open")
		slow.next("open") // and does not say that it has it
		n := 0
		sends := func(refused int, elements ...string) {
			t.Helper()
			n++
			reka.send(`{"type":"change","n":%d,"elements":[%s]}`, n, strings.Join(elements, ","))
			if m := reka.next("taken"); len(m.Refused) != refused {
				t.Fatalf("change %d: refused %v", n, m.Refused)
			}
		}
		sends(0, el("a", "a0", 1, 1, ""), el("b", "a1", 1, 1, ""), el("c", "a2", 1, 1, ""))
		time.Sleep(20 * time.Second)
		sends(0, el("a", "a0", 2, 1, `,"isDeleted":true`))
		sends(1, el("d", "a3", 1, 1, "")) // the file still has a
		time.Sleep(20 * time.Second)
		sends(1, el("d", "a3", 1, 1, "")) // and bence
		slow.slow = false
		slow.got("change")
		synctest.Wait()
		sends(0, el("d", "a3", 1, 1, ""))
		sends(1, el("e", "a4", 1, 1, ""))
		// Without anyone pressing for space it goes in time.
		sends(0, el("b", "a1", 2, 1, `,"isDeleted":true`))
		slow.close()
		time.Sleep(2 * time.Hour)
		sends(0, el("c", "a2", 2, 1, ""))
		time.Sleep(20 * time.Second)
		if m := w.open("cili", sessions.View).next("open"); len(m.Elements) != 2 {
			t.Fatalf("the room has %v", m.Elements)
		}
		w.rooms.Close(t.Context())
		if ids := w.disk.file(t).ids(); ids != "c d" || w.rooms.memory != 0 {
			t.Fatalf("saved %s; %d bytes are still counted", ids, w.rooms.memory)
		}
	})
}

func TestAnImageThatIsOnItsWay(t *testing.T) {
	inTime(t, func(t *testing.T) {
		w := newWorld(t, empty, func(l *Limits) { l.File = 1000 })
		reka, bence := w.open("reka", sessions.Change), w.open("bence", sessions.Change)
		reka.next("open")
		bence.next("open")
		// Bence has the shape, and not its image yet: the Drive asks for it, and waits with saving.
		bence.send(`{"type":"change","n":1,"elements":[%s]}`, el("p", "a0", 1, 1, `,"fileId":"f1"`))
		if m := bence.next("want"); fmt.Sprint(m.Images) != "[f1]" {
			t.Fatalf("asked for %v", m.Images)
		}
		time.Sleep(50 * time.Second)
		if n := w.disk.count(); n != 0 {
			t.Fatalf("%d saves without the image", n)
		}
		reka.in <- frame{true, []byte(picture("f1", 500))}
		reka.next("image")
		time.Sleep(11 * time.Second)
		if f := w.disk.file(t); f.ids() != "p" || f.Files["f1"] == nil {
			t.Fatalf("saved as %+v", f)
		}
		// One that never comes is not waited for for ever.
		bence.send(`{"type":"change","n":2,"elements":[%s]}`, el("q", "a1", 1, 1, `,"fileId":"f2"`))
		time.Sleep(61 * time.Second)
		if f := w.disk.file(t); f.ids() != "p q" {
			t.Fatalf("saved %s", f.ids())
		}
		// And when it comes late, it is saved all the same. There is no space for it before the first one is gone, which
		// nothing shows any more.
		reka.in <- frame{true, []byte(picture("f2", 700))}
		if m := reka.next("image"); m.Why != "full" {
			t.Fatalf("taken: %+v", m)
		}
		bence.send(`{"type":"change","n":3,"elements":[%s]}`, el("p", "a0", 2, 1, `,"fileId":"f1","isDeleted":true`))
		bence.next("taken")
		time.Sleep(61 * time.Second)
		reka.in <- frame{true, []byte(picture("f2", 700))}
		if m := reka.next("image"); m.Why != "" {
			t.Fatalf("refused: %+v", m)
		}
		time.Sleep(11 * time.Second)
		if f := w.disk.file(t); f.Files["f2"] == nil || len(f.Files) != 1 {
			t.Fatalf("saved as %+v", f)
		}
		reka.close()
		bence.close()
		w.rooms.running.Wait()
		if left, _ := os.ReadDir(w.rooms.dir); len(left) != 0 || w.rooms.disk != 0 {
			t.Fatalf("%v is left, and %d bytes are counted", left, w.rooms.disk)
		}
	})
}

func TestWhoIsThereAndWhereTheyPoint(t *testing.T) {
	inTime(t, func(t *testing.T) {
		w := newWorld(t, `{"type":"excalidraw","elements":[`+el("a", "a0", 1, 1, "")+`]}`, nil)
		reka := w.open("reka", sessions.Change)
		reka.next("open")
		if m := reka.next("people"); m.You != 1 || fmt.Sprint(m.People) != "[{1 1 REKA false}]" {
			t.Fatalf("told %+v", m)
		}
		// Reka's second window is the same person; vera only watches, is seen all the same, and points.
		second := w.open("reka", sessions.Change)
		second.next("open")
		reka.next("people")
		reka.send(`{"type":"pointer","x":1,"y":2,"selected":["a"]}`)
		if m := second.next("pointers"); len(m.Pointers) != 1 || m.Pointers[0].ID != 1 || *m.Pointers[0].Y != 2 || len(m.Pointers[0].Selected) != 1 {
			t.Fatalf("told %+v", m)
		}
		vera := w.open("vera", sessions.View)
		vera.next("open")
		if m := reka.next("people"); m.You != 1 || fmt.Sprint(m.People) != "[{1 1 REKA false} {2 1 REKA false} {3 2 VERA false}]" {
			t.Fatalf("told %+v", m)
		}
		if m := vera.next("pointers"); len(m.Pointers) != 1 || fmt.Sprint(m.Pointers[0].Selected) != "[a]" {
			t.Fatalf("who comes later sees %+v", m)
		}
		vera.send(`{"type":"pointer","x":-1e3,"y":7.5,"tool":"laser","down":true,"name":"Reka"}`)
		if m := reka.next("pointers"); len(m.Pointers) != 1 || m.Pointers[0].ID != 3 || *m.Pointers[0].X != -1000 || m.Pointers[0].Tool != "laser" ||
			!m.Pointers[0].Down || m.Pointers[0].Selected != nil {
			t.Fatalf("told %+v", m)
		}
		// Nowhere: without a place, or with one that is none.
		for _, nowhere := range []string{``, `,"x":1e300,"y":0`, `,"x":1`} {
			vera.send(`{"type":"pointer","x":1,"y":1}`)
			reka.next("pointers")
			vera.send(`{"type":"pointer"%s}`, nowhere)
			if m := reka.next("pointers"); m.Pointers[0].X != nil {
				t.Fatalf("%s: told %+v", nowhere, m)
			}
		}
		vera.close()
		if m := reka.next("people"); len(m.People) != 2 {
			t.Fatalf("told %+v", m)
		}
		time.Sleep(5 * time.Minute)
		if w.disk.count() != 0 {
			t.Fatal("pointing saved the drawing")
		}
		reka.close()
		second.close()
		w.rooms.running.Wait()
		if w.disk.count() != 0 {
			t.Fatal("pointing saved the drawing")
		}
	})
}

// Someone on a slow line gets one message of a kind at a time, and the next with where everything is by then.
func TestASlowLineGetsLess(t *testing.T) {
	inTime(t, func(t *testing.T) {
		w := newWorld(t, empty, nil)
		reka, slow := w.open("reka", sessions.Change), w.open("bence", sessions.View)
		slow.slow = true
		reka.next("open")
		slow.next("open")
		slow.next("people")
		for i := range 100 {
			reka.send(`{"type":"pointer","x":%d,"y":0}`, i)
			reka.send(`{"type":"change","n":%d,"elements":[%s]}`, i+1, el("a", "a0", i+1, 1, ""))
			for reka.next("taken").N != int64(i+1) {
			}
		}
		if m := slow.next("pointers"); len(m.Pointers) != 1 {
			t.Fatalf("told %+v", m)
		}
		synctest.Wait()
		if n := len(slow.out); n > 1 { // whether it is saved
			t.Fatalf("%d messages wait on the line", n)
		}
		slow.got("pointers")
		if m := slow.next("pointers"); *m.Pointers[0].X != 99 {
			t.Fatalf("told %+v", m)
		}
		slow.got("change")
		if m := slow.next("change"); m.Elements[0]["version"] != 100.0 {
			t.Fatalf("told %+v", m)
		}
		reka.close()
		slow.close()
		w.rooms.running.Wait()
	})
}

// page is what a browser with the drawing open does with it: what connection.ts does, and Excalidraw's rule.
type page struct {
	*browser
	has   map[string]map[string]any
	known map[string][2]float64
	n     int64
}

func versionOf(e map[string]any) [2]float64 {
	return [2]float64{e["version"].(float64), e["versionNonce"].(float64)}
}

func after(a, b [2]float64) bool { return a[0] > b[0] || a[0] == b[0] && a[1] < b[1] }

// hears takes all that has come, and sends what the Drive lacks.
func (p *page) hears(t *testing.T) {
	for {
		synctest.Wait()
		if len(p.out) == 0 {
			break
		}
		m := p.next("open", "change", "taken", "people", "save")
		if m.Type == "open" {
			p.known = map[string][2]float64{}
		}
		if len(m.Refused) > 0 {
			t.Errorf("refused %v", m.Refused)
		}
		for _, e := range m.Elements {
			id := e["id"].(string)
			p.known[id] = versionOf(e)
			if mine := p.has[id]; mine == nil || after(versionOf(e), versionOf(mine)) {
				p.has[id] = e
			}
		}
	}
	var due []string
	for id, e := range p.has {
		if known, there := p.known[id]; !there || after(versionOf(e), known) {
			b, _ := json.Marshal(e)
			due = append(due, string(b))
			p.known[id] = versionOf(e)
		}
	}
	if len(due) > 0 {
		p.n++
		p.send(`{"type":"change","n":%d,"elements":[%s]}`, p.n, strings.Join(due, ","))
	}
}

// Several people change the same shapes at random, some with a line that comes and goes: in the end all have the same
// drawing, which is what the file holds.
func TestEveryoneEndsWithTheSame(t *testing.T) {
	for seed := range uint64(30) {
		inTime(t, func(t *testing.T) {
			dice := rand.New(rand.NewPCG(seed, 1))
			w := newWorld(t, empty, nil)
			var pages []*page
			for i := range 4 {
				pages = append(pages, &page{browser: w.open(fmt.Sprint(i), sessions.Change), has: map[string]map[string]any{}, known: map[string][2]float64{}})
			}
			for step := range 400 {
				p := pages[dice.IntN(len(pages))]
				id := fmt.Sprintf("e%d", dice.IntN(12))
				switch e := p.has[id]; {
				case dice.IntN(3) == 0:
					p.hears(t)
				case dice.IntN(60) == 0: // the line is gone, and there again
					p.close()
					p.browser = w.open("again", sessions.Change)
				case e == nil:
					var fresh map[string]any
					_ = json.Unmarshal([]byte(el(id+fmt.Sprint("-", step), fmt.Sprintf("a%d", dice.IntN(5)), 1, dice.IntN(1000), "")), &fresh)
					if len(p.has) < 40 {
						p.has[fresh["id"].(string)] = fresh
						p.has[id] = maps.Clone(fresh)
						p.has[id]["id"], p.has[id]["index"] = id, "a9"
					}
				default:
					e = maps.Clone(e)
					e["version"] = e["version"].(float64) + float64(1+dice.IntN(3))
					e["versionNonce"], e["x"] = float64(dice.IntN(1<<30)), float64(step)
					e["isDeleted"] = dice.IntN(5) == 0
					if dice.IntN(4) == 0 {
						e["index"] = fmt.Sprintf("a%d", dice.IntN(9))
					}
					p.has[id] = e
				}
			}
			for range 10 {
				for _, p := range pages {
					p.hears(t)
				}
			}
			content := func(has map[string]map[string]any) string {
				b, _ := json.Marshal(has)
				return string(b)
			}
			indices := map[any]bool{}
			for _, e := range pages[0].has {
				if indices[e["index"]] {
					t.Errorf("seed %d: %v twice", seed, e["index"])
				}
				indices[e["index"]] = true
			}
			for i, p := range pages[1:] {
				if content(p.has) != content(pages[0].has) {
					t.Errorf("seed %d: page %d has another drawing than page 0\n%s\n%s", seed, i+1, content(p.has), content(pages[0].has))
				}
			}
			for _, p := range pages {
				p.close()
			}
			w.rooms.running.Wait()
			saved := map[string]map[string]any{}
			for _, e := range w.disk.file(t).Elements {
				saved[e["id"].(string)] = e
			}
			live := maps.Clone(pages[0].has)
			maps.DeleteFunc(live, func(_ string, e map[string]any) bool { return e["isDeleted"] == true })
			if len(live) < 5 || content(saved) != content(live) {
				t.Errorf("seed %d: the file has %d elements, and the pages %d", seed, len(saved), len(live))
			}
		})
	}
}

// A room with everything a drawing may have deals with a change in a moment.
func BenchmarkAChangeInAFullRoom(b *testing.B) {
	lim := DefaultLimits
	lim.Memory, lim.AllMemory = 1<<30, 1<<30
	rooms, err := New(b.TempDir(), lim, DefaultTiming, slog.New(slog.DiscardHandler))
	if err != nil {
		b.Fatal(err)
	}
	var elements []string
	index := "a0"
	for i := range lim.Elements - 1 {
		elements = append(elements, el(fmt.Sprint("e", i), index, 1, 1, ""))
		index = nextWhole(index)
	}
	d, err := readDrawing(io.NopCloser(strings.NewReader(`{"type":"excalidraw","elements":[`+strings.Join(elements, ",")+`]}`)), rooms.dir, lim)
	if err != nil {
		b.Fatal(err)
	}
	r := newRoom(rooms, Key{1, 1}, "")
	r.d = d
	s := rooms.Session(Person{}, nil)
	for i := 0; b.Loop(); i++ {
		m, err := readMessage(fmt.Appendf(nil, `{"type":"change","n":1,"elements":[%s]}`, el("new", fmt.Sprintf("a%d", i%10), i+1, 1, "")))
		if err != nil {
			b.Fatal(err)
		}
		r.change(s, m)
	}
}
