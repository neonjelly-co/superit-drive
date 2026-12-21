package drawings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/neonjelly-co/superit-drive/internal/sessions"
)

const others = `{"type":"excalidraw","version":2,"source":"else","elements":[{"id":"o","type":"rectangle","index":"a0","version":1,"versionNonce":1}],"appState":{},"files":{}}`

// drew opens the drawing as name, who draws the element id.
func (w *world) drew(name, id string) *browser {
	b := w.open(name, sessions.Change)
	b.next("open")
	b.send(`{"type":"change","n":1,"elements":[%s]}`, el(id, "a"+string("0123456789"[len(id)%10]), 1, 1, ""))
	b.next("taken")
	return b
}

func (d *disk) besideIDs(t *testing.T) (all []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, b := range d.beside {
		var f file
		if err := json.Unmarshal(b, &f); err != nil {
			t.Fatalf("a copy is not JSON: %v", err)
		}
		all = append(all, f.ids())
	}
	return all
}

// Something else writes the file while people draw: it is never overwritten, what they drew is in one copy beside it,
// all of them are told its name, and all of them can open the file as it is now at once.
func TestAFileReplacedWhilePeopleDraw(t *testing.T) {
	for _, saved := range []bool{false, true} {
		inTime(t, func(t *testing.T) {
			w := newWorld(t, empty, nil)
			there := []*browser{w.drew("reka", "r"), w.drew("bence", "be"), w.open("vera", sessions.View)}
			if saved { // what was drawn is in the file already, and the other one did not know of it
				for m := there[0].next("save"); m.State != "saved"; m = there[0].next("save") {
				}
				time.Sleep(10 * time.Second)
				if w.disk.count() == 0 {
					t.Fatal("nothing was saved")
				}
			}
			w.disk.replace(others)
			began := time.Now()
			for i, b := range there {
				m := b.next("closed")
				if m.Why != string(Replaced) || !strings.HasPrefix(m.Copy, "Plan (conflict ") || m.CopyWhy != "" {
					t.Fatalf("person %d is told %+v", i, m)
				}
			}
			if took := time.Since(began); took > time.Minute {
				t.Errorf("it took %v", took)
			}
			// All of them open it again, at the same time.
			for i, name := range []string{"reka", "bence", "vera"} {
				there[i] = w.open(name, sessions.Change)
			}
			for _, b := range there {
				if m := b.next("open", "closed"); len(m.Elements) != 1 || m.Elements[0]["id"] != "o" {
					t.Fatalf("opened again: %+v", m)
				}
			}
			time.Sleep(3 * time.Minute)
			for _, b := range there {
				b.close()
			}
			w.rooms.running.Wait()
			if got := w.disk.besideIDs(t); len(got) != 1 || got[0] != "r be" && got[0] != "be r" {
				t.Fatalf("the copies have %q", got)
			}
			if string(w.disk.content) != others {
				t.Fatalf("the file has %s", w.disk.content)
			}
		})
	}
}

// An idle room notices too. Where nothing was drawn there is nothing to keep.
func TestAFileReplacedWhileNobodyDraws(t *testing.T) {
	inTime(t, func(t *testing.T) {
		w := newWorld(t, empty, nil)
		b := w.open("reka", sessions.Change)
		b.next("open")
		time.Sleep(10 * time.Minute)
		// Of the same time to the second, as a storage has it, but of another length.
		w.disk.mu.Lock()
		w.disk.content = []byte(others)
		w.disk.mu.Unlock()
		began := time.Now()
		if m := b.next("closed"); m.Why != string(Replaced) || m.Copy != "" || m.CopyWhy != "" || time.Since(began) > time.Minute {
			t.Fatalf("told after %v: %+v", time.Since(began), m)
		}
		w.rooms.running.Wait()
		if len(w.disk.beside) != 0 {
			t.Fatal("a copy of nothing was made")
		}
	})
}

// The same bytes with another time are the same drawing: a sync that wrote them again, say.
func TestAFileWrittenAgainAsItWas(t *testing.T) {
	inTime(t, func(t *testing.T) {
		w := newWorld(t, empty, nil)
		b := w.drew("reka", "a")
		w.disk.replace(empty)
		b.close()
		w.rooms.running.Wait()
		if w.disk.file(t).ids() != "a" || len(w.disk.beside) != 0 {
			t.Fatalf("the file has %s, and there are %d copies", w.disk.content, len(w.disk.beside))
		}
	})
}

// Nobody is there any more when the last save finds the file replaced.
func TestAFileReplacedAsTheLastOneLeaves(t *testing.T) {
	inTime(t, func(t *testing.T) {
		w := newWorld(t, empty, nil)
		b := w.drew("reka", "a")
		w.disk.failBeside = []error{ErrBusy, ErrFull, ErrFull, ErrFull, ErrFull}
		w.disk.replace(others)
		b.close()
		w.rooms.running.Wait()
		if got := w.disk.besideIDs(t); len(got) != 1 || got[0] != "a" || string(w.disk.content) != others {
			t.Fatalf("the copies have %q", got)
		}
	})
}

// The copy cannot be saved. Everyone is told within seconds, the drawing can be opened again, and the Drive goes on
// trying.
func TestTheCopyCannotBeSaved(t *testing.T) {
	inTime(t, func(t *testing.T) {
		w := newWorld(t, empty, nil)
		b := w.drew("reka", "a")
		for range 8 {
			w.disk.failBeside = append(w.disk.failBeside, ErrFull)
		}
		time.Sleep(9 * time.Second)
		w.disk.replace(others)
		began := time.Now()
		if m := b.next("closed"); m.Why != string(Replaced) || m.Copy != "" || m.CopyWhy != "full" || time.Since(began) > 15*time.Second {
			t.Fatalf("told after %v: %+v", time.Since(began), m)
		}
		again := w.open("reka", sessions.Change)
		if m := again.next("open", "closed"); len(m.Elements) != 1 || m.Elements[0]["id"] != "o" {
			t.Fatalf("opened again: %+v", m)
		}
		time.Sleep(10 * time.Minute)
		if got := w.disk.besideIDs(t); len(got) != 1 || got[0] != "a" {
			t.Fatalf("the copies have %q", got)
		}
		again.close()
		w.rooms.running.Wait()
		if w.rooms.memory != 0 || len(w.rooms.aside) != 0 || len(w.rooms.open) != 0 {
			t.Fatalf("%d bytes, %d and %d rooms are left", w.rooms.memory, len(w.rooms.aside), len(w.rooms.open))
		}
	})
}

// Whoever may put a file there saves the copy, even one who only looks on. When nobody may, everyone is told at once.
func TestWhoSavesTheCopy(t *testing.T) {
	for _, may := range []string{"vera", "nobody"} {
		inTime(t, func(t *testing.T) {
			w := newWorld(t, empty, nil)
			w.disk.mayAdd = func(name string) bool { return name == may }
			vera := w.open("vera", sessions.View)
			vera.next("open")
			b := w.drew("reka", "a")
			w.disk.replace(others)
			m := b.next("closed")
			if copied := len(w.disk.beside) == 1; m.Why != string(Replaced) || (m.Copy != "") != copied || copied != (may == "vera") ||
				!copied && m.CopyWhy != string(NoAccess) {
				t.Fatalf("%s may: told %+v", may, m)
			}
			w.rooms.running.Wait()
			vera.close()
		})
	}
}

// The Drive stops while the copy still has to be saved: it is tried until the time is over.
func TestTheDriveStoppingBeforeTheCopyIsSaved(t *testing.T) {
	inTime(t, func(t *testing.T) {
		w := newWorld(t, empty, nil)
		b := w.drew("reka", "a")
		for range 6 {
			w.disk.failBeside = append(w.disk.failBeside, errors.New("no answer"))
		}
		w.disk.replace(others)
		b.next("closed")
		time.Sleep(20 * time.Second) // between two tries
		w.disk.mu.Lock()
		w.disk.failBeside = w.disk.failBeside[:2]
		w.disk.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 7*time.Second)
		defer cancel()
		w.rooms.Close(ctx)
		if got := w.disk.besideIDs(t); len(got) != 1 {
			t.Fatalf("the copies have %q", got)
		}
	})
}

// Renamed, everyone goes on, and is told. In the trash, it is over, and nothing is written.
func TestAFileRenamedAndDeletedWhileItIsOpen(t *testing.T) {
	inTime(t, func(t *testing.T) {
		w := newWorld(t, empty, nil)
		b := w.drew("reka", "a")
		w.disk.mu.Lock()
		w.disk.name = "Plan 2.excalidraw"
		w.disk.mu.Unlock()
		if m := b.next("name"); m.Name != "Plan 2.excalidraw" {
			t.Fatalf("told %+v", m)
		}
		late := w.open("bence", sessions.Change)
		if m := late.next("open"); m.Name != "Plan 2.excalidraw" {
			t.Fatalf("opened as %q", m.Name)
		}
		b.send(`{"type":"change","n":2,"elements":[%s]}`, el("b", "a1", 1, 1, ""))
		b.next("taken")
		w.disk.mu.Lock()
		w.disk.gone = true
		saves := w.disk.saves
		w.disk.mu.Unlock()
		for _, b := range []*browser{b, late} {
			if m := b.next("closed"); m.Why != string(Gone) {
				t.Fatalf("told %+v", m)
			}
		}
		w.rooms.running.Wait()
		if w.disk.count() != saves || len(w.disk.beside) != 0 {
			t.Fatal("something was written")
		}
	})
}

// The line of a drawing stays while only rooms write it, from one Drive to the next too, and also when the Drive was
// killed in the middle of a save. After anything else has written it, also an older one of the room's own, it is another.
func TestTheLineOfADrawing(t *testing.T) {
	inTime(t, func(t *testing.T) {
		w := newWorld(t, empty, nil)
		dir := strings.TrimSuffix(w.rooms.dir, "/images")
		restart := func() {
			rooms, err := New(dir, DefaultLimits, DefaultTiming, slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatal(err)
			}
			w.rooms = rooms
		}
		n := 0
		draws := func() string {
			b := w.open("reka", sessions.Change)
			line := b.next("open").Line
			n++
			b.send(`{"type":"change","n":1,"elements":[%s]}`, el(fmt.Sprint("e", n), "a0", 1, 1, ""))
			b.next("taken")
			b.close()
			w.rooms.running.Wait()
			return line
		}
		first := draws()
		if first == "" || draws() != first {
			t.Fatal("the next room has another line")
		}
		older := string(w.disk.content)
		restart()
		if draws() != first {
			t.Fatal("the next Drive has another line")
		}

		// Killed before the storage had taken the save, and after.
		for _, taken := range []bool{false, true} {
			held := w.disk.content
			sums := lines{dir + "/lines"}
			next := []byte(strings.Replace(others, `"o"`, fmt.Sprintf(`"o%v"`, taken), 1))
			sum := func(b []byte) sum {
				s := newSummed(strings.NewReader(string(b)), 0, nil)
				_, _ = io.Copy(io.Discard, s)
				return s.sum()
			}
			if err := sums.write(Key{1, 2}, first, sum(held), sum(next)); err != nil {
				t.Fatal(err)
			}
			if taken {
				w.disk.replace(string(next))
			}
			restart()
			if draws() != first {
				t.Fatalf("killed in a save (taken: %v), the next Drive has another line", taken)
			}
		}

		w.disk.replace(older)
		second := draws()
		if second == first || draws() != second {
			t.Fatal("an older drawing is of the same line")
		}
		w.disk.replace(others)
		if third := draws(); third == second || third == first {
			t.Fatal("another drawing is of the same line")
		}
	})
}
