package drawings

import (
	"testing"
	"time"

	"github.com/neonjelly-co/superit-drive/internal/sessions"
)

// hearsNo fails when a message of one of the types comes within a while.
func (b *browser) hearsNo(types ...string) {
	b.t.Helper()
	b.send(`{"type":"want","images":[]}`) // what came before it is dealt with
	time.Sleep(time.Second)
	for {
		select {
		case f := <-b.out:
			for _, no := range types {
				if m := read(b.t, f); m.Type == no {
					b.t.Fatalf("was told %+v", m)
				}
			}
		default:
			return
		}
	}
}

// numbers are the numbers of those in the room, by name.
func (b *browser) numbers(count int) map[string]int64 {
	b.t.Helper()
	for {
		if m := b.next("people"); len(m.People) == count {
			out := map[string]int64{}
			for _, p := range m.People {
				out[p.Name] = p.ID
			}
			return out
		}
	}
}

func TestFollowing(t *testing.T) {
	inTime(t, func(t *testing.T) {
		w := newWorld(t, empty, nil)
		reka, bence, visitor := w.open("reka", sessions.Change), w.open("bence", sessions.View), w.open("visitor1", sessions.View)
		who := reka.numbers(3)
		show := func(b *browser, x int) { b.send(`{"type":"view","x":%d,"y":0,"width":1280,"height":800}`, x) }
		follow := func(b *browser, name string) { b.send(`{"type":"follow","id":%d}`, who[name]) }

		// Nobody follows: nobody is told, and it is not kept.
		show(reka, 1)
		bence.hearsNo("view")
		follow(bence, "REKA")
		if m := reka.next("followed"); !m.Yes {
			t.Fatalf("told %+v", m)
		}
		show(reka, 2)
		if m := bence.next("view"); m.ID != who["REKA"] || *m.X != 2 || m.Width != 1280 || m.Height != 800 {
			t.Fatalf("told %+v", m)
		}
		// A visitor may follow, and has at once what is shown.
		follow(visitor, "REKA")
		if m := visitor.next("view"); *m.X != 2 {
			t.Fatalf("told %+v", m)
		}
		// One who does not say that it has the last view gets only the newest after it.
		bence.slow = true
		show(reka, 3)
		if m := bence.next("view"); *m.X != 3 {
			t.Fatalf("told %+v", m)
		}
		show(reka, 4)
		show(reka, 5)
		bence.hearsNo("view")
		bence.slow = false
		bence.send(`{"type":"got","of":"view"}`)
		if m := bence.next("view"); *m.X != 5 {
			t.Fatalf("told %+v", m)
		}
		// What is no view changes nothing.
		reka.send(`{"type":"view","x":1,"y":1,"width":0,"height":800}`)
		reka.send(`{"type":"view","x":1,"y":1,"width":1e300,"height":800}`)
		reka.send(`{"type":"view"}`)
		bence.hearsNo("view")

		// It ends for reka with the last one who follows.
		bence.send(`{"type":"follow"}`)
		reka.hearsNo("followed")
		visitor.close()
		if m := reka.next("followed"); m.Yes {
			t.Fatalf("told %+v", m)
		}
		show(reka, 6)
		bence.hearsNo("view")
		// Neither oneself nor nobody can be followed.
		follow(reka, "REKA")
		reka.send(`{"type":"follow","id":99}`)
		reka.hearsNo("followed", "view")
		reka.close()
		bence.close()
	})
}

// Whoever asks last follows, so that no two windows move each other, not by way of a third one either.
func TestFollowingGoesInNoCircle(t *testing.T) {
	inTime(t, func(t *testing.T) {
		w := newWorld(t, empty, nil)
		all := map[string]*browser{}
		for _, name := range []string{"a", "b", "c"} {
			all[name] = w.open(name, sessions.Change)
		}
		who := all["a"].numbers(3)
		all["a"].send(`{"type":"follow","id":%d}`, who["B"])
		all["b"].next("followed")
		all["b"].send(`{"type":"follow","id":%d}`, who["C"])
		all["c"].next("followed")
		all["c"].send(`{"type":"follow","id":%d}`, who["A"])
		if m := all["a"].next("followed"); !m.Yes {
			t.Fatalf("told %+v", m)
		}
		// b would close the circle: it stops following c, and a goes on following b.
		if m := all["b"].next("unfollowed"); m.ID != who["C"] {
			t.Fatalf("told %+v", m)
		}
		if m := all["c"].next("followed"); m.Yes {
			t.Fatalf("told %+v", m)
		}
		all["b"].send(`{"type":"view","x":7,"y":0,"width":10,"height":10}`)
		if m := all["a"].next("view"); *m.X != 7 {
			t.Fatalf("told %+v", m)
		}
		for _, b := range all {
			b.close()
		}
	})
}

// An outsider who may only watch is there by name, and nobody is told where they point; a member who may only view is
// one of the others. A guest who may no longer draw becomes one who only watches.
func TestWhoOnlyWatchesIsQuiet(t *testing.T) {
	inTime(t, func(t *testing.T) {
		w := newWorld(t, empty, nil)
		reka, bence, guest, visitor := w.open("reka", sessions.Change), w.open("bence", sessions.View), w.open("guest1", sessions.Change), w.open("visitor1", sessions.View)
		if m := visitor.next("open"); m.May != "watch" {
			t.Fatalf("opened as %+v", m)
		}
		if m := bence.next("open"); m.May != "view" {
			t.Fatalf("opened as %+v", m)
		}
		who := reka.numbers(4)
		visitor.send(`{"type":"pointer","x":1,"y":1,"selected":["a"]}`)
		reka.send(`{"type":"follow","id":%d}`, who["VISITOR1"])
		visitor.hearsNo("followed")
		reka.hearsNo("pointers")
		bence.send(`{"type":"pointer","x":2,"y":2}`)
		if m := reka.next("pointers"); len(m.Pointers) != 1 || m.Pointers[0].ID != who["BENCE"] {
			t.Fatalf("told %+v", m)
		}
		if m := visitor.next("pointers"); len(m.Pointers) != 1 { // they see the others
			t.Fatalf("told %+v", m)
		}

		guest.send(`{"type":"pointer","x":3,"y":3,"selected":["a"]}`)
		if m := reka.next("pointers"); *m.Pointers[0].X != 3 || len(m.Pointers[0].Selected) != 1 {
			t.Fatalf("told %+v", m)
		}
		reka.send(`{"type":"follow","id":%d}`, who["GUEST1"])
		guest.next("followed")
		guest.session.Lost(sessions.View)
		if m := guest.next("may"); m.May != "watch" {
			t.Fatalf("told %+v", m)
		}
		if m := guest.next("followed"); m.Yes {
			t.Fatalf("told %+v", m)
		}
		watching := 0
		for _, p := range reka.next("people").People {
			if p.Watches {
				watching++
			}
		}
		if watching != 2 {
			t.Fatalf("%d are told to watch", watching)
		}
		if m := reka.next("pointers"); m.Pointers[0].X != nil || m.Pointers[0].Selected == nil || len(m.Pointers[0].Selected) != 0 {
			t.Fatalf("told %+v", m)
		}
		guest.send(`{"type":"pointer","x":4,"y":4}`)
		reka.hearsNo("pointers")
		bence.session.Lost(sessions.View) // it was so already
		for _, b := range []*browser{reka, bence, guest, visitor} {
			b.close()
		}
	})
}
