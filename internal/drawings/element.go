package drawings

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// element is one shape of a drawing: the few of its fields a room works with, and all of it as it came. The room
// never writes it anew from the fields it knows, so whatever else is in it stays.
type element struct {
	id string
	// version and nonce decide which of two copies of an element stands (newer).
	version, nonce int64
	// index is where it lies among the others: a fractional index, compared as text.
	index   string
	deleted bool
	// image is the id of the image it shows, or "".
	image string
	raw   []byte
}

// room is what an element takes in memory, about: its text, and what the room keeps beside it.
func (e *element) size() int64 { return int64(len(e.raw)) + elementOverhead }

const elementOverhead = 256

// newer says whether the copy e of an element stands against the copy old. It is Excalidraw's own rule
// (data/reconcile.ts, with the room's copy as the local one): the higher version, and of the same version the lower
// nonce, so that everyone who has both keeps the same one. The same copy again is not newer.
func (e *element) newer(old *element) bool {
	if e.version != old.version {
		return e.version > old.version
	}
	return e.nonce < old.nonce
}

const (
	// maxID is the longest id of an element or an image. Excalidraw's are 21 and 40 characters.
	maxID = 128
	// maxWhole is the largest whole number that JavaScript holds exactly.
	maxWhole = 1<<53 - 1
)

// errOdd is what is wrong with an element that no Excalidraw makes.
var errOdd = errors.New("not an element")

func odd(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errOdd, fmt.Sprintf(format, args...))
}

// fields are the values of an element's fields that are looked at, as written; nil for one it does not have. Of a
// field written twice the last counts, as in a browser.
type fields struct {
	id, kind, version, nonce, index, deleted, fileID, link []byte
	x, y, width, height                                    []byte
}

func (f *fields) of(key string) *[]byte {
	switch key {
	case "id":
		return &f.id
	case "type":
		return &f.kind
	case "version":
		return &f.version
	case "versionNonce":
		return &f.nonce
	case "index":
		return &f.index
	case "isDeleted":
		return &f.deleted
	case "fileId":
		return &f.fileID
	case "link":
		return &f.link
	case "x":
		return &f.x
	case "y":
		return &f.y
	case "width":
		return &f.width
	case "height":
		return &f.height
	}
	return nil
}

// readElement reads the next element, of at most most bytes, as it stands: fields it lacks are zero.
func readElement(s *scanner, most int) (*element, *fields, error) {
	var b bytes.Buffer
	to := &short{to: &b, left: most}
	var f fields
	first := true
	_ = to.WriteByte('{')
	err := s.object(func(key string) error {
		if !first {
			if err := to.WriteByte(','); err != nil {
				return err
			}
		}
		first = false
		name, err := json.Marshal(key)
		if err != nil {
			return err
		}
		if _, err := to.Write(name); err != nil {
			return err
		}
		if err := to.WriteByte(':'); err != nil {
			return err
		}
		from := b.Len()
		if err := s.value(to); err != nil {
			return err
		}
		if at := f.of(key); at != nil {
			*at = bytes.Clone(b.Bytes()[from:])
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	if err := to.WriteByte('}'); err != nil {
		return nil, nil, err
	}
	raw := bytes.Clone(b.Bytes())
	if !utf8.Valid(raw) {
		raw = bytes.ToValidUTF8(raw, []byte("\uFFFD")) // a browser takes no message with anything else in it
	}
	e := &element{raw: raw}
	if err := e.take(&f); err != nil {
		return nil, nil, err
	}
	return e, &f, nil
}

// take reads the fields a room works with. One that is not there is zero, as Excalidraw has it for old files; one that
// is something else than it should be is not an element's.
func (e *element) take(f *fields) error {
	text := func(name string, raw []byte, to *string) error {
		if raw == nil || string(raw) == "null" {
			return nil
		}
		if raw[0] != '"' {
			return odd("its %s is no text", name)
		}
		return json.Unmarshal(raw, to)
	}
	whole := func(name string, raw []byte, to *int64) error {
		if raw == nil || string(raw) == "null" {
			return nil
		}
		var n float64
		if err := json.Unmarshal(raw, &n); err != nil || n != float64(int64(n)) || n < 0 || n > maxWhole {
			return odd("its %s is no whole number", name)
		}
		*to = int64(n)
		return nil
	}
	if err := errors.Join(
		text("id", f.id, &e.id), text("index", f.index, &e.index), text("fileId", f.fileID, &e.image),
		whole("version", f.version, &e.version), whole("versionNonce", f.nonce, &e.nonce)); err != nil {
		return err
	}
	if len(e.id) > maxID || len(e.image) > maxID {
		return odd("its id is too long")
	}
	e.deleted = string(f.deleted) == "true"
	return nil
}

// checkChange says whether an element that a browser sent may go into the drawing, and from there to everyone else's
// browser. Nothing is trusted that the sender's own Excalidraw would have made sure of:
//
//   - it has an id, a version and a valid index: an index that is not one stops the editor of whoever has it, for good;
//   - it is where numbers say;
//   - its link runs nothing (runs);
//   - it is no "iframe", which holds a page of HTML that Excalidraw shows as it is. Its AI tools make them, and
//     Drawings has none. One in an uploaded file stays in it, unshown (web/src/drawings).
//
// An "embeddable" (a page of another site) may be there: the editor shows its address, never the page.
func checkChange(e *element, f *fields) error {
	var kind, link string
	switch {
	case e.id == "":
		return odd("it has no id")
	case e.version < 1:
		return odd("it has no version")
	case !validIndex(e.index):
		return odd("its index is none")
	case f.kind == nil || json.Unmarshal(f.kind, &kind) != nil || kind == "":
		return odd("it has no type")
	case kind == "iframe":
		return odd("it holds a page")
	case f.link != nil && json.Unmarshal(f.link, &link) != nil:
		return odd("its link is no text")
	case runs(link):
		return odd("its link runs a script")
	}
	for _, raw := range [][]byte{f.x, f.y, f.width, f.height} {
		var n float64
		if raw == nil || raw[0] == 'n' || json.Unmarshal(raw, &n) != nil {
			return odd("it is nowhere")
		}
	}
	return nil
}

var scheme = regexp.MustCompile(`^[a-z][a-z0-9+.-]*:`)

// runs says whether a link would run or show what is in the link itself, read as a browser reads it: spaces and
// control characters in it count for nothing. (The editor opens only links to other pages, and the page's policy lets
// no script in a link run: this keeps such a link out of the file.)
func runs(link string) bool {
	plain := strings.Map(func(r rune) rune {
		if r <= ' ' || r == 0x7f {
			return -1
		}
		return r
	}, strings.ToLower(link[:min(len(link), 256)]))
	switch scheme.FindString(plain) {
	case "javascript:", "vbscript:", "data:", "blob:", "file:":
		return true
	}
	return false
}

// The order of elements is a fractional index: text that sorts, with a new one possible between any two (the npm
// package fractional-indexing). It is a whole number written so that it sorts ("a0" to "az", then "b00" and so on; "Zz"
// and below for less), and a fraction after it.
const digits = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// maxIndex is the longest index taken. One grows by a character for every few elements put between the same two.
const maxIndex = 512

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
	whole := 0
	switch head := index[0]; {
	case head >= 'a' && head <= 'z':
		whole = int(head-'a') + 2
	case head >= 'A' && head <= 'Z':
		whole = int('Z'-head) + 2
	}
	return whole > 0 && len(index) >= whole && index != "A"+strings.Repeat("0", 26) &&
		(len(index) == whole || index[len(index)-1] != '0')
}

// nextIndex is the whole number after index, itself a whole number.
func nextIndex(index string) string {
	b := []byte(index)
	for i := len(b) - 1; i > 0; i-- {
		if d := strings.IndexByte(digits, b[i]); d < len(digits)-1 {
			b[i] = digits[d+1]
			return string(b)
		}
		b[i] = '0'
	}
	// All its digits were the last one: one digit more. ('a' to 'z' are all a drawing's order ever needs from "a0" on.)
	return string(b[0]+1) + string(b[1:]) + "0"
}

// with is the element's text with the field key set to value (JSON), in its place or added at the end.
func with(raw []byte, key string, value []byte) ([]byte, error) {
	var b bytes.Buffer
	b.Grow(len(raw) + len(key) + len(value) + 4)
	s := newScanner(bytes.NewReader(raw))
	found := false
	sep := byte('{')
	put := func(k string) {
		b.WriteByte(sep)
		sep = ','
		name, _ := json.Marshal(k)
		b.Write(name)
		b.WriteByte(':')
	}
	err := s.object(func(k string) error {
		if k != key {
			put(k)
			return s.value(&b)
		}
		if !found {
			put(k)
			b.Write(value)
		}
		found = true
		return s.value(nowhere{})
	})
	if err != nil {
		return nil, err
	}
	if !found {
		put(key)
		b.Write(value)
	}
	b.WriteByte('}')
	return bytes.Clone(b.Bytes()), nil
}

// set sets a text field of the element, in its text too.
func (e *element) set(key, value string) error {
	v, err := json.Marshal(value)
	if err != nil {
		return err
	}
	raw, err := with(e.raw, key, v)
	if err != nil {
		return err
	}
	e.raw = raw
	switch key {
	case "id":
		e.id = value
	case "index":
		e.index = value
	}
	return nil
}
