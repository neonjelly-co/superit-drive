package transfers

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"
)

// ErrBusy is returned by Gate.Wait when its turn did not come in time, or when too many outsiders wait already.
var ErrBusy = errors.New("every transfer slot is taken")

// A Class is who a transfer is for. Members may use every slot; outsiders (visitors who came with a public link, and
// later guests) may hold at most a few of them at once, so that people from outside can never take the Drive away from
// the project's own members.
type Class int

const (
	// Members are the project's members, signed in through the reverse proxy.
	Members Class = iota
	// Outsiders are everyone else: visitors with a public link.
	Outsiders
)

// Gate lets at most a fixed number of transfers be in flight, of which outsiders may hold at most a smaller number.
// The rest wait their turn, each class in a line of its own, in the order they came.
//
// When a slot is free, a member takes it; an outsider takes it only while outsiders hold fewer than their share. When
// one is given back, the first member waiting gets it; only when no member waits does the first outsider (while
// outsiders hold fewer than their share). So outsiders never keep members waiting beyond the slots outsiders may hold,
// and members may use every slot while no outsider needs one.
//
// There are two ways to wait:
//
//   - Wait: the request itself waits in line. Downloads wait this way: while they wait, nothing of theirs is held but
//     an idle connection. At most MaxOutsidersWaiting outsiders wait this way at once; more are told at once that the
//     Drive is busy, so that a crowd from outside costs a bounded number of connections.
//   - Try, with a key: the request is refused at once when it is not its turn, and its key keeps its place in line.
//     Uploads wait this way, because an upload kept waiting would have its bytes fill the connection's buffers
//     meanwhile, and because the interface can then show it as waiting. When the key's turn comes, a slot is kept for
//     it for Hold; trying again with the key takes it. A key not tried again within Forget loses its place. At most
//     MaxOutsidersWaiting outsiders' keys are kept at once (those whose turn came included): beyond that, an outsider's
//     new key is refused without a place, as if it had none, so that strangers sending new keys cost a bounded amount of
//     memory however fast they send them.
type Gate struct {
	mu sync.Mutex
	// free is how many slots nobody holds. It is below zero while more are in use than Spare leaves.
	free int
	// outsiders is how many slots outsiders hold, those kept for an outsider's key included; never more than share.
	outsiders, share int
	// lines are those waiting for a slot, one line per class, in the order they came. The members' line is empty
	// whenever a slot is free; the outsiders' line whenever a slot is free and outsiders hold fewer than their share.
	// A request that gives up is taken out of its line at once (leave): a line never holds more than those waiting now.
	lines [2][]*waiter
	// waitingOutsiders counts the outsiders waiting in line themselves (Wait).
	waitingOutsiders int
	// keys is every key in line, or holding a slot kept for it; keyedOutsiders how many of them are outsiders'.
	keys           map[string]*waiter
	keyedOutsiders int
	// keyedMembers is how many of the keys are members'.
	keyedMembers int
	// owned is how many of the keys each owner has (TryAs): those in line and those a slot is kept for.
	owned map[string]int

	hold, forget time.Duration
	now          func() time.Time
}

// How long a slot is kept for a key whose turn came, and how long a key keeps its place without being tried again.
const (
	Hold   = 30 * time.Second
	Forget = time.Minute
)

// MaxOutsidersWaiting is the most outsiders that wait in line themselves at once, and the most outsiders' keys kept at
// once.
const MaxOutsidersWaiting = 64

// MaxMembersKeys is the most members' keys kept at once: far more than the members of a project send transfers at
// once, and a bound on what one of them can make the Drive remember by asking with a new key each time while every slot
// is taken.
const MaxMembersKeys = 1024

// KeysEach is the most keys one owner keeps at once, in line or with a slot kept for them: one member, one guest, or
// the visitors of one link together. A key costs nothing to send, and a slot is kept Hold for each whose turn comes:
// without a bound of their own, one person sending new keys and never coming for a slot had every slot of their class
// kept for them, and every upload of everyone else refused. The interface sends one file at a time, with one key.
func KeysEach(c Class) int {
	if c == Outsiders {
		return 2
	}
	return 4
}

type waiter struct {
	class Class
	owner string        // whose key it is; "" for nobody's
	key   string        // "" for a request waiting itself
	ready chan struct{} // closed when a request waiting itself gets its slot
	given bool          // the slot is the waiter's
	tried time.Time     // when the key was last tried
	keep  *time.Timer   // gives back a slot kept for a key that does not come for it
}

// NewGate makes a gate with slots slots, of which outsiders may hold at most outsiderSlots.
func NewGate(slots, outsiderSlots int) *Gate {
	return &Gate{free: slots, share: min(outsiderSlots, slots), keys: map[string]*waiter{}, owned: map[string]int{}, hold: Hold, forget: Forget, now: time.Now}
}

// Wait takes a slot for a transfer of class c, waiting in line for its turn until ctx ends or max has passed (then
// ErrBusy). An outsider who would be one too many in line gets ErrBusy at once. Call release when the transfer is over.
func (g *Gate) Wait(ctx context.Context, c Class, max time.Duration) (release func(), err error) {
	g.mu.Lock()
	if g.mayTake(c) {
		g.take(c)
		g.mu.Unlock()
		return g.releaser(c), nil
	}
	if c == Outsiders {
		if g.waitingOutsiders >= MaxOutsidersWaiting {
			g.mu.Unlock()
			return nil, ErrBusy
		}
		g.waitingOutsiders++
	}
	w := &waiter{class: c, ready: make(chan struct{})}
	g.lines[c] = append(g.lines[c], w)
	g.mu.Unlock()

	timer := time.NewTimer(max)
	defer timer.Stop()
	select {
	case <-w.ready:
		return g.releaser(c), nil
	case <-ctx.Done():
		err = ctx.Err()
	case <-timer.C:
		err = ErrBusy
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if w.given { // its turn came just as it gave up: the slot goes on
		g.giveBack(c)
		g.handOn()
	} else {
		g.leave(w)
		if c == Outsiders {
			g.waitingOutsiders--
		}
	}
	return nil, err
}

// leave takes w, which gave up before its turn came, out of its line. It must not stay there until a slot is handed
// on: while outsiders hold their whole share none is handed to their line, and whoever came and left meanwhile would
// be kept, without bound. g.mu must be held.
func (g *Gate) leave(w *waiter) {
	line := g.lines[w.class]
	i := slices.Index(line, w)
	if i < 0 {
		return
	}
	copy(line[i:], line[i+1:])
	line[len(line)-1] = nil // let go of it
	g.lines[w.class] = line[:len(line)-1]
}

// Try takes a slot for a transfer of class c if one is free for it, or if one is kept for key. Otherwise ok is false,
// and key (when not empty) keeps its place in line, or keeps waiting in it: try again with it. Call release when the
// transfer is over.
func (g *Gate) Try(c Class, key string) (release func(), ok bool) {
	return g.TryAs(c, "", key)
}

// TryAs is Try for a key of owner's: a new key keeps a place only while its owner has fewer than KeysEach kept, in
// line and with a slot kept for them together. One more keeps none, as if it had no key, until one of the others has
// gone: taken its slot, not come for it, or been forgotten.
func (g *Gate) TryAs(c Class, owner, key string) (release func(), ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if w := g.keys[key]; key != "" && w != nil {
		if w.given {
			w.keep.Stop()
			g.dropKey(w)
			return g.releaser(w.class), true
		}
		w.tried = g.now()
		return nil, false
	}
	if g.mayTake(c) {
		g.take(c)
		return g.releaser(c), true
	}
	if key != "" {
		if c == Outsiders && g.keyedOutsiders >= MaxOutsidersWaiting {
			g.forgetIn(Outsiders)
			if g.keyedOutsiders >= MaxOutsidersWaiting {
				return nil, false // too many outsiders keep a place already: this one keeps none
			}
		}
		if c == Members && g.keyedMembers >= MaxMembersKeys {
			g.forgetIn(Members)
			if g.keyedMembers >= MaxMembersKeys {
				return nil, false // as for outsiders: asked again, it takes a place once others have gone
			}
		}
		if owner != "" && g.owned[owner] >= KeysEach(c) {
			g.forgetIn(c)
			if g.owned[owner] >= KeysEach(c) {
				return nil, false // its owner keeps enough places already
			}
		}
		w := &waiter{class: c, owner: owner, key: key, tried: g.now()}
		g.keys[key] = w
		if owner != "" {
			g.owned[owner]++
		}
		if c == Outsiders {
			g.keyedOutsiders++
		} else {
			g.keyedMembers++
		}
		g.lines[c] = append(g.lines[c], w)
	}
	return nil, false
}

// dropKey forgets the key of w, if it is still w's. g.mu must be held.
func (g *Gate) dropKey(w *waiter) {
	if g.keys[w.key] != w {
		return
	}
	delete(g.keys, w.key)
	if w.owner != "" {
		if g.owned[w.owner]--; g.owned[w.owner] <= 0 {
			delete(g.owned, w.owner)
		}
	}
	if w.class == Outsiders {
		g.keyedOutsiders--
	} else {
		g.keyedMembers--
	}
}

// forgetIn takes out of a class's line the keys not tried again within forget, which would otherwise lose their place
// only when their turn comes. g.mu must be held.
func (g *Gate) forgetIn(c Class) {
	line := g.lines[c][:0]
	for _, w := range g.lines[c] {
		if w.key != "" && g.now().Sub(w.tried) > g.forget {
			g.dropKey(w)
			continue
		}
		line = append(line, w)
	}
	clear(g.lines[c][len(line):]) // let go of those taken out
	g.lines[c] = line
}

// Waiting says whether key is in line, its turn not yet come.
func (g *Gate) Waiting(key string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	w := g.keys[key]
	return w != nil && !w.given
}

// mayTake says whether a transfer of class c may take a free slot at once: a member whenever one is free (nobody is in
// their line then), an outsider while outsiders also hold fewer than their share (and then nobody is in theirs). g.mu
// must be held.
func (g *Gate) mayTake(c Class) bool {
	return g.free > 0 && (c == Members || g.outsiders < g.share)
}

func (g *Gate) take(c Class) {
	g.free--
	if c == Outsiders {
		g.outsiders++
	}
}

func (g *Gate) giveBack(c Class) {
	g.free++
	if c == Outsiders {
		g.outsiders--
	}
}

// Spare leaves n slots fewer to transfers until release is called, for something else that takes the memory they would.
// No transfer is ended for it: those in flight above what is left go on, and none begins until they are over.
func (g *Gate) Spare(n int) (release func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.free -= n
	return sync.OnceFunc(func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.free += n
		g.handOn()
	})
}

// releaser gives the slot back, once however often it is called.
func (g *Gate) releaser(c Class) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.giveBack(c)
			g.handOn()
		})
	}
}

// handOn gives free slots to those first in line, members before outsiders, and outsiders only while they hold fewer
// than their share: a request waiting itself gets it at once, a key has it kept for it. Keys forgotten lose their
// place (requests that gave up have left the line already). g.mu must be held.
func (g *Gate) handOn() {
	for g.free > 0 {
		c := Members
		if len(g.lines[Members]) == 0 {
			if len(g.lines[Outsiders]) == 0 || g.outsiders >= g.share {
				return
			}
			c = Outsiders
		}
		w := g.lines[c][0]
		g.lines[c][0] = nil
		g.lines[c] = g.lines[c][1:]
		switch {
		case w.key == "":
			g.take(c)
			w.given = true
			if c == Outsiders {
				g.waitingOutsiders--
			}
			close(w.ready)
		case g.now().Sub(w.tried) > g.forget:
			g.dropKey(w)
		default:
			g.take(c)
			w.given = true
			w.keep = time.AfterFunc(g.hold, func() { g.notCome(w) })
		}
	}
}

// notCome gives back a slot kept for a key that did not come for it in time.
func (g *Gate) notCome(w *waiter) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.keys[w.key] != w {
		return // it came for it meanwhile
	}
	g.dropKey(w)
	g.giveBack(w.class)
	g.handOn()
}
