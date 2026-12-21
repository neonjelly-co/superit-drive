package office

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"slices"
)

// The WebSocket between the editor's page and the editor, as the Drive passes it on for guests and visitors: what the
// page sends is read message by message, and only what they may send goes on (FromPage); what the editor sends goes on as
// it comes, with its own address put right in the two messages that name it (ToPage).
//
// Both read a frame's few first bytes and pass the rest on as it comes, so however long a message is, little of it is
// held at once.

const (
	// headMost is how much of a message from the page is read before it is decided on. A line that must be read whole to
	// decide is much shorter; the page's longest messages are a pasted picture's, of which only the first word counts.
	headMost = 64 << 10
	// messageMost is the longest message taken from the page.
	messageMost = 64 << 20
	// pieceMost is how much is read and written at once.
	pieceMost = 16 << 10
)

// ErrFrame is something the other side sent that is not a WebSocket's frame, or not one the Drive passes on: the
// connection ends.
var ErrFrame = errors.New("not a frame the Drive passes on")

const (
	opMore   = 0 // more of the message before
	opText   = 1
	opBinary = 2
	opClose  = 8
	opPong   = 10
)

type frame struct {
	fin    bool
	op     byte
	size   uint64
	masked bool
	key    [4]byte
}

func (f frame) control() bool { return f.op >= opClose }

// readFrame reads the start of a frame, up to what it carries. What a peer may not send is ErrFrame: bits that only an
// extension gives a meaning (the Drive agrees on none), a kind of frame there is not, and a control frame that is long or
// in parts.
func readFrame(r *bufio.Reader, masked bool) (frame, error) {
	var b [8]byte
	if _, err := io.ReadFull(r, b[:2]); err != nil {
		return frame{}, err
	}
	f := frame{fin: b[0]&0x80 != 0, op: b[0] & 0x0f, masked: b[1]&0x80 != 0, size: uint64(b[1] & 0x7f)}
	if b[0]&0x70 != 0 || (f.op > opBinary && f.op < opClose) || f.op > opPong || f.masked != masked ||
		(f.control() && (!f.fin || f.size > 125)) {
		return frame{}, ErrFrame
	}
	switch f.size {
	case 126:
		if _, err := io.ReadFull(r, b[:2]); err != nil {
			return frame{}, err
		}
		f.size = uint64(binary.BigEndian.Uint16(b[:2]))
	case 127:
		if _, err := io.ReadFull(r, b[:8]); err != nil {
			return frame{}, err
		}
		if f.size = binary.BigEndian.Uint64(b[:8]); f.size>>63 != 0 {
			return frame{}, ErrFrame
		}
	}
	if masked {
		if _, err := io.ReadFull(r, f.key[:]); err != nil {
			return frame{}, err
		}
	}
	return f, nil
}

// start is the first bytes of a frame, before what it carries. A masked one has the key 0, which leaves the bytes as they
// are: the mask is there for what lies between a browser and a server, and there is nothing between the Drive and the
// editor.
func (f frame) start() []byte {
	b := []byte{f.op, 0}
	if f.fin {
		b[0] |= 0x80
	}
	switch {
	case f.size < 126:
		b[1] = byte(f.size)
	case f.size < 1<<16:
		b[1] = 126
		b = binary.BigEndian.AppendUint16(b, uint16(f.size))
	default:
		b[1] = 127
		b = binary.BigEndian.AppendUint64(b, f.size)
	}
	if f.masked {
		b[1] |= 0x80
		b = append(b, 0, 0, 0, 0)
	}
	return b
}

// payload reads what a frame carries, unmasked.
type payload struct {
	r    *bufio.Reader
	left uint64
	key  [4]byte
	at   int
}

func (f frame) payload(r *bufio.Reader) *payload { return &payload{r: r, left: f.size, key: f.key} }

func (p *payload) Read(b []byte) (int, error) {
	if p.left == 0 {
		return 0, io.EOF
	}
	if uint64(len(b)) > p.left {
		b = b[:p.left]
	}
	n, err := p.r.Read(b)
	for i := range b[:n] {
		b[i] ^= p.key[p.at&3]
		p.at++
	}
	p.left -= uint64(n)
	if err == io.EOF && p.left > 0 {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

// FromPage passes on to the editor what its page sends, until either ends: the messages that passes lets through, each as
// one whole or none of it, and the frames that only keep the connection (ping, pong, close) as they are. passes is asked
// once for each message, with its start and whether that is all of it. What was asked about is what is sent: a message
// that came in parts goes on with the parts it was asked about put together.
func FromPage(editor io.Writer, page *bufio.Reader, passes func(message []byte, whole bool) bool) error {
	var (
		head       []byte // the start of the message, until it is decided on
		op         byte   // the message's kind; opMore while there is none
		length     uint64 // how long it is so far
		decided    bool   // it was asked about, and
		goes       bool   // it goes on, and
		begun      bool   // some of it was sent
		scratch    = make([]byte, pieceMost)
		out        = make([]byte, 0, 1<<10)
		sendWhole  = func(b []byte) error { _, err := editor.Write(b); return err }
		nextIsMore = func() bool { return op != opMore }
	)
	for {
		f, err := readFrame(page, true)
		if err != nil {
			return err
		}
		body := f.payload(page)
		if f.control() {
			if _, err := io.ReadFull(body, scratch[:f.size]); err != nil {
				return err
			}
			out = append(append(out[:0], f.start()...), scratch[:f.size]...)
			if err := sendWhole(out); err != nil {
				return err
			}
			continue
		}
		if (f.op == opMore) != nextIsMore() {
			return ErrFrame // more of nothing, or a message inside another
		}
		if f.op != opMore {
			op, length, decided, goes, begun, head = f.op, 0, false, false, false, head[:0]
		}
		if f.size > messageMost || length+f.size > messageMost {
			return ErrFrame
		}
		length += f.size

		if !decided {
			n := int(min(body.left, uint64(headMost-len(head))))
			at := len(head)
			head = slices.Grow(head, n)[:at+n]
			if _, err := io.ReadFull(body, head[at:]); err != nil {
				return err
			}
			whole := f.fin && body.left == 0
			if !whole && len(head) < headMost {
				continue // all of this part is read, and the next is wanted
			}
			decided = true
			goes = passes(head, whole)
		}
		if goes {
			g := frame{fin: f.fin, op: opMore, size: body.left, masked: true}
			if !begun {
				g.op, g.size = op, uint64(len(head))+body.left
			}
			out = append(out[:0], g.start()...)
			if !begun {
				out = append(out, head...)
			}
			begun = true
			if err := sendWhole(out); err != nil {
				return err
			}
			if _, err := io.CopyBuffer(struct{ io.Writer }{editor}, body, scratch); err != nil {
				return err
			}
		} else if _, err := io.CopyBuffer(struct{ io.Writer }{io.Discard}, body, scratch); err != nil {
			return err
		}
		if f.fin {
			op = opMore
		}
		if decided && cap(head) > 4<<10 {
			head = nil // a long message's start is not kept for the short ones after it
		}
		if cap(out) > 4<<10 {
			out = make([]byte, 0, 1<<10)
		}
	}
}

// namesItsAddress are the messages of the editor that hold its own address: that of a video or a sound in the document.
var namesItsAddress = [][]byte{[]byte("graphicselection:"), []byte("presentationinfo:")}

// ToPage passes on to its page what the editor sends, until either ends, with old replaced by new in the messages that
// hold the editor's own address. turn is held while a message is on its way, so whoever holds it can send one of their
// own (SessionOver) between two others.
func ToPage(page io.Writer, editor *bufio.Reader, old, new string, turn chan struct{}) error {
	scratch := make([]byte, pieceMost)
	within := false // a message is on its way, and turn held
	var put *replacer
	defer func() {
		if within {
			<-turn
		}
	}()
	for {
		f, err := readFrame(editor, false)
		if err != nil {
			return err
		}
		if !f.control() && (f.op == opMore) != within {
			return ErrFrame
		}
		if !within {
			turn <- struct{}{}
		}
		body := f.payload(editor)
		if !f.control() && f.op != opMore {
			within, put = true, nil
			start, _ := editor.Peek(int(min(f.size, 24)))
			if slices.ContainsFunc(namesItsAddress, func(m []byte) bool { return bytes.HasPrefix(start, m) }) {
				put = &replacer{to: page, op: f.op, old: []byte(old), new: []byte(new)}
			}
		}
		if put != nil && !f.control() {
			if _, err = io.CopyBuffer(put, body, scratch); err == nil && f.fin {
				err = put.end()
			}
		} else {
			// Short ones, as most are, in one write.
			b := append(f.start(), make([]byte, min(body.left, pieceMost))...)
			at := len(b) - int(min(body.left, pieceMost))
			if _, err = io.ReadFull(body, b[at:]); err == nil {
				if _, err = page.Write(b); err == nil {
					_, err = io.CopyBuffer(struct{ io.Writer }{page}, body, scratch)
				}
			}
		}
		if !f.control() && f.fin {
			within = false
		}
		if !within {
			<-turn
		}
		if err != nil {
			return err
		}
	}
}

// replacer sends a message on in parts, with old replaced by new, holding back no more than old may still begin in.
type replacer struct {
	to       io.Writer
	op       byte
	old, new []byte
	held     []byte
}

func (r *replacer) Write(p []byte) (int, error) {
	r.held = append(r.held, p...)
	var out []byte
	for {
		i := bytes.Index(r.held, r.old)
		if i < 0 {
			break
		}
		out = append(append(out, r.held[:i]...), r.new...)
		r.held = r.held[i+len(r.old):]
	}
	if keep := len(r.old) - 1; len(r.held) > keep {
		out = append(out, r.held[:len(r.held)-keep]...)
		r.held = append([]byte(nil), r.held[len(r.held)-keep:]...)
	}
	if len(out) == 0 {
		return len(p), nil
	}
	return len(p), r.send(out, false)
}

func (r *replacer) end() error { return r.send(r.held, true) }

func (r *replacer) send(b []byte, last bool) error {
	f := frame{fin: last, op: r.op, size: uint64(len(b))}
	r.op = opMore
	_, err := r.to.Write(append(f.start(), b...))
	return err
}

// SessionOver is what tells the editor's page that the session has ended for good, as the editor itself would: it does
// not try to connect again, and says so to the page around it (Session_Closed).
func SessionOver() []byte {
	const say = "close: ownertermination"
	return append(append(frame{fin: true, op: opText, size: uint64(len(say))}.start(), say...), Goodbye()...)
}

// Goodbye is the frame that closes a WebSocket, saying that whoever sends it is going away: the page connects again.
func Goodbye() []byte {
	return append(frame{fin: true, op: opClose, size: 2}.start(), 1001>>8, 1001&0xff)
}
