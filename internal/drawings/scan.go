package drawings

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// A drawing's file and a message both come from outside, and can be long: an image in them is one string of megabytes.
// So they are read by this scanner and not by encoding/json: it copies a value to where it goes as it reads it, holding
// a buffer of a few kilobytes whatever the value's length; it goes only maxDepth deep; and it takes an object's keys
// exactly as written, where encoding/json takes "LINK" for "link", and a browser does not.

const (
	// maxDepth is how deep a value may nest. Excalidraw's own go six deep, and customData is anyone's.
	maxDepth = 64
	// maxKey is the longest key of an object that is looked at, in bytes as written.
	maxKey = 1 << 10
)

// errNotJSON is what the scanner says of text that is not JSON, or nests too deep.
var errNotJSON = errors.New("not valid JSON")

func notJSON(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errNotJSON, fmt.Sprintf(format, args...))
}

// sink takes a value as it is read. *bytes.Buffer and *bufio.Writer are ones.
type sink interface {
	io.Writer
	io.ByteWriter
	io.StringWriter
}

// nowhere is a sink that keeps nothing.
type nowhere struct{}

func (nowhere) Write(p []byte) (int, error)       { return len(p), nil }
func (nowhere) WriteByte(byte) error              { return nil }
func (nowhere) WriteString(s string) (int, error) { return len(s), nil }

// scanner reads JSON. A value copied to a sink is copied as written, without the spaces between its parts.
type scanner struct{ r *bufio.Reader }

func newScanner(r io.Reader) *scanner { return &scanner{bufio.NewReaderSize(r, 16<<10)} }

// scanText reads JSON that is in memory already. Most of it is short, and comes many times a second.
func scanText(b []byte) *scanner {
	return &scanner{bufio.NewReaderSize(bytes.NewReader(b), min(len(b), 4<<10))}
}

// ended is the error for a read that failed in the middle of a value: the text ended too soon, or its source failed.
func ended(err error) error {
	if err == io.EOF {
		return notJSON("it ends too soon")
	}
	return err
}

// peek is the next byte that is not a space, left to be read.
func (s *scanner) peek() (byte, error) {
	for {
		b, err := s.r.ReadByte()
		if err != nil {
			return 0, ended(err)
		}
		switch b {
		case ' ', '\t', '\n', '\r':
		default:
			return b, s.r.UnreadByte()
		}
	}
}

// expect reads the byte want, after any spaces.
func (s *scanner) expect(want byte) error {
	b, err := s.peek()
	if err != nil {
		return err
	}
	if b != want {
		return notJSON("%q where %q belongs", b, want)
	}
	_, err = s.r.ReadByte()
	return err
}

// end reads the spaces to the end of the text, and says whether anything else is left.
func (s *scanner) end() error {
	switch b, err := s.peek(); {
	case errors.Is(err, errNotJSON):
		return nil
	case err != nil:
		return err
	default:
		return notJSON("%q after its end", b)
	}
}

// object reads an object, and calls each with every key when its value is next. each must read the value.
func (s *scanner) object(each func(key string) error) error {
	return s.list('{', '}', func() error {
		var name bytes.Buffer
		if err := s.text(&short{to: &name, left: maxKey}); err != nil {
			return err
		}
		if err := s.expect(':'); err != nil {
			return err
		}
		var key string
		if err := json.Unmarshal(name.Bytes(), &key); err != nil {
			return notJSON("%v", err)
		}
		return each(key)
	})
}

// array reads an array, and calls each when a value of it is next. each must read the value.
func (s *scanner) array(each func() error) error { return s.list('[', ']', each) }

func (s *scanner) list(open, close byte, each func() error) error {
	if err := s.expect(open); err != nil {
		return err
	}
	b, err := s.peek()
	if err != nil {
		return err
	}
	if b == close {
		return s.expect(close)
	}
	for {
		if err := each(); err != nil {
			return err
		}
		if b, err = s.peek(); err != nil {
			return err
		}
		if b == close {
			return s.expect(close)
		}
		if err := s.expect(','); err != nil {
			return err
		}
	}
}

// value reads any value and copies it to to.
func (s *scanner) value(to sink) error { return s.nested(to, maxDepth) }

func (s *scanner) nested(to sink, deep int) error {
	b, err := s.peek()
	if err != nil {
		return err
	}
	switch b {
	case '"':
		return s.text(to)
	case '{', '[':
		if deep == 0 {
			return notJSON("it nests more than %d deep", maxDepth)
		}
		closing := b + 2 // '{' and '}', '[' and ']' are two apart
		if err := to.WriteByte(b); err != nil {
			return err
		}
		first := true
		err := s.list(b, closing, func() error {
			if !first {
				if err := to.WriteByte(','); err != nil {
					return err
				}
			}
			first = false
			if b == '{' {
				if err := s.text(to); err != nil {
					return err
				}
				if err := s.expect(':'); err != nil {
					return err
				}
				if err := to.WriteByte(':'); err != nil {
					return err
				}
			}
			return s.nested(to, deep-1)
		})
		if err != nil {
			return err
		}
		return to.WriteByte(closing)
	}
	return s.word(to)
}

// text reads a string and copies it, quotes included.
func (s *scanner) text(to sink) error {
	if err := s.expect('"'); err != nil {
		return err
	}
	if err := to.WriteByte('"'); err != nil {
		return err
	}
	for {
		// Whatever is in the buffer, up to the first byte that means something: an image is copied a buffer at a time.
		if _, err := s.r.Peek(1); err != nil {
			return ended(err)
		}
		chunk, _ := s.r.Peek(s.r.Buffered())
		n := 0
		for n < len(chunk) && chunk[n] != '"' && chunk[n] != '\\' && chunk[n] >= ' ' {
			n++
		}
		if n > 0 {
			if _, err := to.Write(chunk[:n]); err != nil {
				return err
			}
			_, _ = s.r.Discard(n)
			continue
		}
		b, _ := s.r.ReadByte()
		switch {
		case b == '"':
			return to.WriteByte('"')
		case b != '\\':
			return notJSON("a control character in a string")
		}
		if err := s.escape(to); err != nil {
			return err
		}
	}
}

// escape reads what comes after a backslash.
func (s *scanner) escape(to sink) error {
	b, err := s.r.ReadByte()
	if err != nil {
		return ended(err)
	}
	digits := 0
	switch b {
	case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
	case 'u':
		digits = 4
	default:
		return notJSON("the escape \\%c", b)
	}
	out := [6]byte{'\\', b}
	for i := range digits {
		d, err := s.r.ReadByte()
		if err != nil {
			return ended(err)
		}
		if !(d >= '0' && d <= '9' || d >= 'a' && d <= 'f' || d >= 'A' && d <= 'F') {
			return notJSON("the escape \\u with %q", d)
		}
		out[2+i] = d
	}
	_, err = to.Write(out[:2+digits])
	return err
}

// word reads a number, true, false or null. No number that means anything is as long as 64 bytes.
func (s *scanner) word(to sink) error {
	var word [64]byte
	n := 0
	for {
		b, err := s.r.ReadByte()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if !(b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b == '-' || b == '+' || b == '.' || b == 'E') {
			_ = s.r.UnreadByte()
			break
		}
		if n == len(word) {
			return notJSON("a number too long")
		}
		word[n] = b
		n++
	}
	if !json.Valid(word[:n]) {
		return notJSON("%q", word[:n])
	}
	_, err := to.Write(word[:n])
	return err
}

// raw is the next value, of at most most bytes.
func (s *scanner) raw(most int) ([]byte, error) {
	var b bytes.Buffer
	if err := s.value(&short{to: &b, left: most}); err != nil {
		return nil, err
	}
	return bytes.Clone(b.Bytes()), nil
}

// errTooLong is what short says when more comes than may.
var errTooLong = errors.New("too long")

// short is a sink that takes at most left bytes.
type short struct {
	to   sink
	left int
}

func (s *short) take(n int) error {
	if n > s.left {
		return errTooLong
	}
	s.left -= n
	return nil
}

func (s *short) Write(p []byte) (int, error) {
	if err := s.take(len(p)); err != nil {
		return 0, err
	}
	return s.to.Write(p)
}

func (s *short) WriteByte(b byte) error {
	if err := s.take(1); err != nil {
		return err
	}
	return s.to.WriteByte(b)
}

func (s *short) WriteString(p string) (int, error) {
	if err := s.take(len(p)); err != nil {
		return 0, err
	}
	return s.to.WriteString(p)
}

// start is a sink that also keeps the first bytes that went through it.
type start struct {
	to   sink
	head []byte // as long as its capacity at most
}

func (s *start) Write(p []byte) (int, error) {
	s.head = append(s.head, p[:min(len(p), cap(s.head)-len(s.head))]...)
	return s.to.Write(p)
}

func (s *start) WriteByte(b byte) error {
	if len(s.head) < cap(s.head) {
		s.head = append(s.head, b)
	}
	return s.to.WriteByte(b)
}

func (s *start) WriteString(p string) (int, error) {
	s.head = append(s.head, p[:min(len(p), cap(s.head)-len(s.head))]...)
	return s.to.WriteString(p)
}
