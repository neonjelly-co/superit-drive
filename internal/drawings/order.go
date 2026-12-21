package drawings

import (
	"slices"
	"strconv"
	"strings"
)

// The order of elements is a fractional index: text that sorts, with a new one possible between any two (the npm
// package fractional-indexing, whose rules these are). It is a whole number written so that it sorts ("a0" to "az",
// then "b00" and so on; "Zz" and below for less), and a fraction after it.
//
// No two elements may have the same one. Excalidraw gives one of them another when they do, but each browser to its
// own copy, as if somebody had moved the shape there: with several people that is as many changes that nobody made, and
// where someone only watches it stands against the real ones. So the room does it, and before anyone sees it (settle).
const digits = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// maxIndex is the longest index taken. One grows by a character for every few elements put between the same two.
const maxIndex = 512

// wholeLength is how long the whole number is that starts with head, or 0 if none does.
func wholeLength(head byte) int {
	switch {
	case head >= 'a' && head <= 'z':
		return int(head-'a') + 2
	case head >= 'A' && head <= 'Z':
		return int('Z'-head) + 2
	}
	return 0
}

// validIndex says whether the package would take an index.
func validIndex(index string) bool {
	if index == "" || len(index) > maxIndex {
		return false
	}
	for i := range len(index) {
		if strings.IndexByte(digits, index[i]) < 0 {
			return false
		}
	}
	whole := wholeLength(index[0])
	return whole > 0 && len(index) >= whole && index != "A"+strings.Repeat("0", 26) &&
		(len(index) == whole || index[len(index)-1] != '0')
}

// nextWhole is the whole number after n, or "" when there is none.
func nextWhole(n string) string {
	b := []byte(n)
	for i := len(b) - 1; i > 0; i-- {
		if d := strings.IndexByte(digits, b[i]); d < len(digits)-1 {
			b[i] = digits[d+1]
			return string(b)
		}
		b[i] = '0'
	}
	// All its digits were the last one.
	switch head := b[0]; {
	case head == 'z':
		return ""
	case head == 'Z':
		return "a0"
	case head < 'Z':
		return string(head+1) + string(b[1:len(b)-1])
	default:
		return string(head+1) + string(b[1:]) + "0"
	}
}

// between is an index after a and before b, or after a alone when b is "". Both are valid, and a is before b.
func between(a, b string) string {
	whole, fraction := a[:wholeLength(a[0])], a[wholeLength(a[0]):]
	if b != "" && strings.HasPrefix(b, whole) { // a whole number is never the start of a longer one
		return whole + midway(fraction, b[len(whole):])
	}
	if next := nextWhole(whole); next != "" && (b == "" || next < b) {
		return next
	}
	return whole + midway(fraction, "")
}

// midway is a fraction after a and before b, or after a alone when b is "".
func midway(a, b string) string {
	if b != "" {
		n := 0
		for n < len(b) && (n < len(a) && a[n] == b[n] || n >= len(a) && b[n] == '0') {
			n++
		}
		if n > 0 {
			return b[:n] + midway(a[min(n, len(a)):], b[n:])
		}
	}
	low, high := 0, len(digits)
	if a != "" {
		low = strings.IndexByte(digits, a[0])
	}
	if b != "" {
		high = strings.IndexByte(digits, b[0])
	}
	if high-low > 1 {
		return string(digits[(low+high+1)/2])
	}
	if len(b) > 1 {
		return b[:1]
	}
	return string(digits[low]) + midway(a[min(1, len(a)):], "")
}

// lateNonce is above every versionNonce that an Excalidraw makes: of two copies of the same version the other stands.
const lateNonce = 1 << 31

// settle gives elements an index of their own, that have just been put into the drawing and came with one that another
// element has: the next one that is free, as Excalidraw would. Those that were there keep theirs, so that what everyone
// has already stays as it is. The element is changed as if somebody had moved it, a version up, so that every browser
// takes it, the sender's included; but whoever changes it at the same moment wins, and it is settled again.
// It returns those it changed, and how much more (or less) memory they take.
func (d *drawing) settle(came []*element) (settled []*element, more int64) {
	if len(came) == 0 {
		return nil, 0
	}
	fresh := make(map[*element]bool, len(came))
	for _, e := range came {
		fresh[e] = true
	}
	taken := make([]string, 0, len(d.elements))
	for _, e := range d.elements {
		if !fresh[e] {
			taken = append(taken, e.index)
		}
	}
	slices.Sort(taken)
	inOrder(came)
	var twice []*element
	for _, e := range came {
		if at, there := slices.BinarySearch(taken, e.index); there {
			twice = append(twice, e)
		} else {
			taken = slices.Insert(taken, at, e.index)
		}
	}
	for _, e := range twice {
		at, _ := slices.BinarySearch(taken, e.index)
		after := ""
		if at+1 < len(taken) {
			after = taken[at+1]
		}
		index := between(e.index, after)
		if len(index) > maxIndex { // somebody makes them so: the shape goes on top of all others
			index = between(taken[len(taken)-1], "")
		}
		was := e.size()
		if e.move(index) != nil {
			continue // it was read from this very text, so this does not happen
		}
		more += e.size() - was
		settled = append(settled, e)
		at, _ = slices.BinarySearch(taken, index)
		taken = slices.Insert(taken, at, index)
	}
	return settled, more
}

// move gives the element another index, as a change of its own.
func (e *element) move(index string) error {
	if err := e.set("index", index); err != nil {
		return err
	}
	for _, f := range []struct {
		key string
		to  *int64
		n   int64
	}{{"version", &e.version, e.version + 1}, {"versionNonce", &e.nonce, lateNonce}} {
		raw, err := with(e.raw, f.key, strconv.AppendInt(nil, f.n, 10))
		if err != nil {
			return err
		}
		e.raw, *f.to = raw, f.n
	}
	return nil
}
