package drawings

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/neonjelly-co/superit-drive/internal/sessions"
)

func aDisk(content string) *disk {
	return &disk{content: []byte(content), changed: time.Unix(1_700_000_000, 0)}
}

// Whatever outsiders have open, a member can open as many drawings more as are kept for members, whoever came first,
// and also when the members who had them open with an outsider have left.
func TestOutsidersLeaveRoomForMembers(t *testing.T) {
	inTime(t, func(t *testing.T) {
		w := newWorld(t, empty, func(l *Limits) { l.Rooms, l.Outsiders.Rooms = 4, 2 })
		var there []*browser
		defer func() {
			for _, b := range there {
				b.close()
			}
		}()
		in := func(item int64, name string) *browser {
			t.Helper()
			b := w.openAt(item, aDisk(empty), name, sessions.Change)
			if m := b.next("open", "closed"); m.Type != "open" {
				t.Fatalf("%s at %d: %+v", name, item, m)
			}
			there = append(there, b)
			return b
		}
		out := func(item int64, name string) {
			t.Helper()
			b := w.openAt(item, aDisk(empty), name, sessions.Change)
			if m := b.next("open", "closed"); m.Why != string(Busy) {
				t.Fatalf("%s at %d: %+v", name, item, m)
			}
			<-b.ended
		}
		host := in(1, "reka")
		first := in(1, "guest1")
		in(2, "visitor1")
		out(3, "guest1")
		in(2, "guest2") // it is open already, and takes nothing more
		host.close()    // the guest stays in it
		in(3, "reka")
		out(3, "visitor2")
		in(4, "bence")
		out(5, "reka") // now it is full for everyone
		first.close()  // and one is free again, for whoever comes
		time.Sleep(time.Second)
		in(5, "guest3")
	})
}

func TestOutsidersLeaveMemoryForMembers(t *testing.T) {
	inTime(t, func(t *testing.T) {
		drawing := func(size int) string {
			return `{"type":"excalidraw","elements":[` + el("big", "a0", 1, 1, `,"text":"`+strings.Repeat("x", size)+`"`) + `]}`
		}
		w := newWorld(t, empty, func(l *Limits) { l.AllMemory, l.Outsiders.Memory = 200_000, 100_000 })
		// Larger than their share, it is never theirs, and nobody else's while nobody else has it.
		large := aDisk(drawing(120_000))
		if m := w.openAt(1, large, "visitor1", sessions.View).next("open", "closed"); m.Why != string(Large) {
			t.Fatalf("told %+v", m)
		}
		member := w.openAt(1, large, "reka", sessions.Change)
		for member.next("open", "closed").Type != "open" { // the room is ending
			member = w.openAt(1, large, "reka", sessions.Change)
		}
		if m := w.openAt(1, large, "guest1", sessions.Change).next("open", "closed"); m.Why != string(Large) {
			t.Fatalf("told %+v", m)
		}
		member.close()
		w.rooms.running.Wait()

		half := aDisk(drawing(60_000))
		guest := w.openAt(2, half, "guest1", sessions.Change)
		guest.next("open")
		if m := w.openAt(3, aDisk(drawing(60_000)), "visitor1", sessions.View).next("open", "closed"); m.Why != string(Busy) {
			t.Fatalf("told %+v", m)
		}
		// The guest draws up to their share, and a member in the same drawing beyond it.
		reka := w.openAt(2, half, "reka", sessions.Change)
		reka.next("open")
		change := func(b *browser, id string, size int) message {
			b.send(`{"type":"change","n":1,"elements":[%s]}`, el(id, "a1", 1, 1, `,"text":"`+strings.Repeat("x", size)+`"`))
			return b.next("taken")
		}
		if m := change(guest, "g", 60_000); len(m.Refused) != 1 {
			t.Fatalf("a guest beyond their share: %+v", m)
		}
		if m := change(reka, "r", 60_000); len(m.Refused) != 0 {
			t.Fatalf("a member within the whole: %+v", m)
		}
		if m := change(guest, "g2", 10); len(m.Refused) != 1 {
			t.Fatalf("a guest, with their share full: %+v", m)
		}
		guest.close()
		reka.close()
		w.rooms.running.Wait()
		if w.rooms.memory != 0 || w.rooms.disk != 0 || w.rooms.outside != (Share{}) {
			t.Fatalf("%d and %d bytes are left, and %+v", w.rooms.memory, w.rooms.disk, w.rooms.outside)
		}
	})
}

// What a guest drew and the storage does not take keeps its place in the outsiders' share when they have left: coming
// and going, they do not fill the members'.
func TestWhatAGuestLeavesUnsavedIsInTheirShare(t *testing.T) {
	inTime(t, func(t *testing.T) {
		w := newWorld(t, empty, func(l *Limits) { l.Rooms, l.Outsiders.Rooms = 4, 2 })
		var disks []*disk
		for i := range 2 {
			d := aDisk(empty)
			for range 100 {
				d.fail = append(d.fail, ErrFull)
			}
			disks = append(disks, d)
			b := w.openAt(int64(i), d, "guest1", sessions.Change)
			b.next("open")
			b.send(`{"type":"change","n":1,"elements":[%s]}`, el("a", "a0", 1, 1, ""))
			b.next("taken")
			b.close()
		}
		time.Sleep(time.Minute)
		if m := w.openAt(3, aDisk(empty), "guest1", sessions.Change).next("open", "closed"); m.Why != string(Busy) {
			t.Fatalf("told %+v", m)
		}
		for _, d := range disks {
			d.mu.Lock()
			d.fail = nil
			d.mu.Unlock()
		}
		time.Sleep(2 * time.Minute)
		if m := w.openAt(3, aDisk(empty), "guest1", sessions.Change).next("open", "closed"); m.Type != "open" {
			t.Fatalf("told %+v", m)
		}
		if disks[0].file(t).ids() != "a" || disks[1].file(t).ids() != "a" {
			t.Fatal("not saved")
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		w.rooms.Close(ctx)
	})
}

// A guest is told what their drawing was saved as when it was replaced. A visitor hears nothing of another file.
func TestAVisitorHearsOfNoOtherFile(t *testing.T) {
	inTime(t, func(t *testing.T) {
		w := newWorld(t, empty, nil)
		guest, visitor := w.drew("guest1", "a"), w.open("visitor1", sessions.View)
		visitor.next("open")
		w.disk.replace(others)
		if m := guest.next("closed"); m.Copy == "" {
			t.Fatalf("the guest is told %+v", m)
		}
		if m := visitor.next("closed"); m.Why != string(Replaced) || m.Copy != "" || m.CopyWhy != "" {
			t.Fatalf("the visitor is told %+v", m)
		}
	})
}

// A room forgets who left once it has known very many, and nobody who is there gets another number.
func TestARoomDoesNotKeepEveryoneWhoEverCame(t *testing.T) {
	inTime(t, func(t *testing.T) {
		w := newWorld(t, empty, nil)
		reka := w.open("reka", sessions.Change)
		reka.next("open")
		for i := range maxPersons + 5 {
			b := w.open(fmt.Sprint("visitor", i), sessions.View)
			b.next("open")
			b.close()
		}
		again := w.open("reka", sessions.Change)
		m := again.next("people")
		if len(m.People) != 2 || m.People[0].Who != 1 || m.People[1].Who != 1 {
			t.Fatalf("there are %+v", m.People)
		}
		if n := len(w.rooms.open[Key{1, 2}].persons); n > maxPersons {
			t.Fatalf("it knows %d", n)
		}
		again.close()
		reka.close()
	})
}
