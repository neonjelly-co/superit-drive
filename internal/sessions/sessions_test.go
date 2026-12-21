package sessions

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// A person whose access a test changes, with what their session's side was told.
type person struct {
	mu    sync.Mutex
	may   May
	until time.Time
	err   error
	asked int
	told  []May
}

func (p *person) set(may May) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.may = may
}

func (p *person) check(context.Context) (May, time.Time, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.asked++
	if !p.until.IsZero() && !time.Now().Before(p.until) {
		return Nothing, time.Time{}, nil
	}
	return p.may, p.until, p.err
}

func (p *person) lost(now May) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.told = append(p.told, now)
}

func (p *person) heard(t *testing.T, want ...May) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if !slices.Equal(p.told, want) {
		t.Fatalf("the session was told %v, want %v", p.told, want)
	}
}

// limited is a register whose editors "office" and "drawings" have limits; it is not running.
func limited() *Register {
	return New(func(editor string) Limits {
		switch editor {
		case "office":
			return Limits{Guest: 2, Link: 3, Outsiders: 5}
		case "drawings":
			return Limits{Guest: 1, Link: 1, Outsiders: 1}
		}
		return Limits{}
	}, time.Now, slog.New(slog.DiscardHandler))
}

// running is limited, running for as long as the test's bubble does.
func running(t *testing.T) *Register {
	r := limited()
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); r.Run(ctx) }()
	t.Cleanup(func() { stop(); <-done })
	return r
}

func enter(t *testing.T, r *Register, p *person) *Entry {
	t.Helper()
	e, err := r.Enter(context.Background(), Session{Editor: "office", Guest: 1, Check: p.check, Lost: p.lost})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestLimits(t *testing.T) {
	r := limited()
	open := func(editor string, guest, link int64) (*Entry, error) {
		p := &person{may: View}
		return r.Enter(context.Background(), Session{Editor: editor, Guest: guest, Link: link, Check: p.check, Lost: p.lost})
	}
	in := func(editor string, guest, link int64) *Entry {
		t.Helper()
		e, err := open(editor, guest, link)
		if err != nil {
			t.Fatalf("%s, guest %d, link %d: %v", editor, guest, link, err)
		}
		return e
	}
	out := func(editor string, guest, link int64, want error) {
		t.Helper()
		if _, err := open(editor, guest, link); !errors.Is(err, want) {
			t.Fatalf("%s, guest %d, link %d: %v, want %v", editor, guest, link, err, want)
		}
	}
	first := in("office", 1, 0)
	in("office", 1, 0)
	out("office", 1, 0, ErrGuestFull)
	// A link's id is not a guest's, whatever number both have.
	in("office", 0, 1)
	in("office", 0, 1)
	in("office", 0, 1)
	out("office", 0, 1, ErrLinkFull)
	out("office", 0, 2, ErrFull)
	out("office", 2, 0, ErrFull)
	// Members are never counted, and never kept out.
	for range 20 {
		in("office", 0, 0)
	}
	// Another editor has limits of its own, and one without any lets no outsider in.
	in("drawings", 1, 0)
	out("drawings", 2, 0, ErrFull)
	in("drawings", 0, 0)
	out("other", 0, 1, ErrLinkFull)
	in("other", 0, 0)
	// Leaving twice makes room once.
	first.Leave()
	first.Leave()
	in("office", 2, 0)
	out("office", 2, 0, ErrFull)
}

func TestASessionThatDoesNotStartDoesNotCount(t *testing.T) {
	r := limited()
	for range 5 {
		gone := &person{may: Nothing}
		if _, err := r.Enter(context.Background(), Session{Editor: "drawings", Guest: 1, Check: gone.check, Lost: gone.lost}); !errors.Is(err, ErrNoAccess) {
			t.Fatalf("without access: %v", err)
		}
		broken := &person{may: Change, err: errors.New("no index")}
		if _, err := r.Enter(context.Background(), Session{Editor: "drawings", Guest: 1, Check: broken.check, Lost: broken.lost}); !errors.Is(err, broken.err) {
			t.Fatalf("without an answer: %v", err)
		}
		gone.heard(t)
		broken.heard(t)
	}
	p := &person{may: View}
	if _, err := r.Enter(context.Background(), Session{Editor: "drawings", Guest: 1, Check: p.check, Lost: p.lost}); err != nil {
		t.Fatal(err)
	}
}

func TestLoweredThenGone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := running(t)
		p, other := &person{may: Change}, &person{may: Change}
		e := enter(t, r, p)
		enter(t, r, other)
		r.Again()
		synctest.Wait()
		p.heard(t)

		p.set(View)
		r.Again()
		synctest.Wait()
		p.heard(t, View)
		// More access is for a new session.
		p.set(Change)
		r.Again()
		synctest.Wait()
		p.heard(t, View)
		if e.May() != View {
			t.Fatalf("the session may %v", e.May())
		}
		p.set(Nothing)
		r.Again()
		r.Again()
		synctest.Wait()
		p.heard(t, View, Nothing)
		// Gone is the last word.
		p.set(Change)
		r.Again()
		time.Sleep(3 * Every)
		synctest.Wait()
		p.heard(t, View, Nothing)
		other.heard(t)
	})
}

func TestASessionThatLeftIsToldNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := running(t)
		p := &person{may: Change}
		enter(t, r, p).Leave()
		p.set(Nothing)
		r.Again()
		synctest.Wait()
		p.heard(t)
	})
}

func TestAnEndDateEndsTheSessionWhenItComes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := running(t)
		p := &person{may: Change, until: time.Now().Add(17 * time.Second)}
		enter(t, r, p)
		time.Sleep(16 * time.Second)
		synctest.Wait()
		p.heard(t)
		time.Sleep(time.Second)
		synctest.Wait()
		p.heard(t, Nothing)

		// One given while the session is open.
		later := &person{may: Change}
		enter(t, r, later)
		later.mu.Lock()
		later.until = time.Now().Add(5 * time.Second)
		later.mu.Unlock()
		r.Again()
		time.Sleep(5 * time.Second)
		synctest.Wait()
		later.heard(t, Nothing)
	})
}

func TestEverySessionIsAskedAboutNowAndThen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := running(t)
		p := &person{may: Change}
		enter(t, r, p)
		p.set(Nothing)
		time.Sleep(Every)
		synctest.Wait()
		p.heard(t, Nothing)
	})
}

func TestAFailedCheckIsTriedAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := running(t)
		p := &person{may: Change}
		enter(t, r, p)
		p.mu.Lock()
		p.may, p.err = Nothing, errors.New("the index is busy")
		p.mu.Unlock()
		r.Again()
		synctest.Wait()
		p.heard(t)
		p.mu.Lock()
		p.err = nil
		p.mu.Unlock()
		time.Sleep(retry)
		synctest.Wait()
		p.heard(t, Nothing)
	})
}

// Access taken away after the session's own look, and before Enter returned, is noticed.
func TestAChangeWhileASessionStartsIsNotMissed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := running(t)
		p := &person{may: Change}
		first := true
		check := func(ctx context.Context) (May, time.Time, error) {
			may, until, err := p.check(ctx)
			if first {
				first = false
				p.set(Nothing)
				r.Again()
				synctest.Wait() // the register has asked meanwhile, and knows more than this answer
			}
			return may, until, err
		}
		if _, err := r.Enter(context.Background(), Session{Editor: "office", Guest: 1, Check: check, Lost: p.lost}); !errors.Is(err, ErrNoAccess) {
			t.Fatalf("let in: %v", err)
		}
		p.heard(t)
	})
}

// A closer that takes for ever holds up nobody: not whoever makes a change, not other sessions, not the register. It
// hears of what came meanwhile once it is done, the last of it only.
func TestASlowCloserHoldsUpNobody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := running(t)
		slow, other := &person{may: Change}, &person{may: Change}
		release := make(chan struct{})
		var e *Entry
		e, err := r.Enter(context.Background(), Session{Editor: "office", Guest: 1, Check: slow.check, Lost: func(now May) {
			slow.lost(now)
			if now == View {
				<-release
			}
			if now == Nothing {
				e.Leave() // no lock is held
			}
		}})
		if err != nil {
			t.Fatal(err)
		}
		enter(t, r, other)
		slow.set(View)
		r.Again()
		synctest.Wait()
		slow.heard(t, View)

		slow.set(Nothing)
		other.set(Nothing)
		r.Again()
		synctest.Wait()
		slow.heard(t, View)
		other.heard(t, Nothing)

		close(release)
		synctest.Wait()
		slow.heard(t, View, Nothing)
		// The one that ended made room; the other counts until it leaves.
		enter(t, r, &person{may: View})
		if _, err := r.Enter(context.Background(), Session{Editor: "office", Guest: 1, Check: other.check, Lost: other.lost}); !errors.Is(err, ErrGuestFull) {
			t.Fatalf("a session told to end, and still open: %v", err)
		}
	})
}
