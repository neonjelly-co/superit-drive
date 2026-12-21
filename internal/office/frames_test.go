package office

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

// masked is a frame as a browser sends it.
func masked(fin bool, op byte, body []byte) []byte {
	f := frame{fin: fin, op: op, size: uint64(len(body)), masked: true}
	b := f.start()
	key := []byte{0x11, 0x22, 0x33, 0x44}
	copy(b[len(b)-4:], key)
	for i, c := range body {
		b = append(b, c^key[i&3])
	}
	return b
}

func plain(fin bool, op byte, body []byte) []byte {
	return append(frame{fin: fin, op: op, size: uint64(len(body))}.start(), body...)
}

type message struct {
	op   byte
	body string
}

// messages reads all the messages in b, each put together from its frames.
func messages(t *testing.T, b []byte, isMasked bool) (out []message) {
	t.Helper()
	r := bufio.NewReader(bytes.NewReader(b))
	var now message
	for {
		f, err := readFrame(r, isMasked)
		if err == io.EOF {
			if now.op != opMore {
				t.Fatal("a message has no end")
			}
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(f.payload(r))
		if err != nil {
			t.Fatal(err)
		}
		if f.control() {
			out = append(out, message{f.op, string(body)})
			continue
		}
		if (f.op == opMore) != (now.op != opMore) {
			t.Fatalf("a frame of kind %d within a message of kind %d", f.op, now.op)
		}
		if f.op != opMore {
			now = message{op: f.op}
		}
		now.body += string(body)
		if f.fin {
			out = append(out, now)
			now = message{}
		}
	}
}

func TestFromPage(t *testing.T) {
	big := strings.Repeat("0123456789", 30_000)
	passes := func(m []byte, whole bool) bool { return bytes.HasPrefix(m, []byte("yes")) }
	in := bytes.Join([][]byte{
		masked(true, opText, []byte("yes one")),
		masked(true, opText, []byte("no")),
		masked(true, opText, nil),
		masked(false, opText, []byte("y")), // in parts, with a ping between them
		masked(true, 9, []byte("ping")),
		masked(false, opMore, []byte("es t")),
		masked(false, opMore, nil),
		masked(true, opMore, []byte("wo")),
		masked(false, opText, []byte("n")),
		masked(false, opMore, []byte("o y")),
		masked(true, opMore, []byte("es")),
		masked(true, opBinary, []byte("yes "+big)),
		masked(true, opBinary, []byte("no "+big)),
		masked(false, opText, []byte("yes "+big)),
		masked(true, opMore, []byte(big)),
		masked(true, opPong, nil),
		masked(true, opText, []byte("yes, last")),
		masked(true, opClose, []byte{3, 232}),
	}, nil)
	want := []message{{opText, "yes one"}, {9, "ping"}, {opText, "yes two"}, {opBinary, "yes " + big}, {opText, "yes " + big + big}, {opPong, ""},
		{opText, "yes, last"}, {opClose, "\x03\xe8"}}
	for _, r := range []io.Reader{bytes.NewReader(in), &trickle{b: in}} {
		var out bytes.Buffer
		if err := FromPage(&out, bufio.NewReaderSize(r, 4<<10), passes); err != io.EOF {
			t.Fatal(err)
		}
		got := messages(t, out.Bytes(), true)
		if len(got) != len(want) {
			t.Fatalf("%d messages went on, want %d", len(got), len(want))
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("message %d is %d %.40q (%d), want %.40q", i, got[i].op, got[i].body, len(got[i].body), want[i].body)
			}
		}
	}
}

// trickle gives its bytes a few at a time.
type trickle struct{ b []byte }

func (r *trickle) Read(p []byte) (int, error) {
	if len(r.b) == 0 {
		return 0, io.EOF
	}
	n := copy(p, r.b[:min(len(r.b), 1+rand.IntN(700))])
	r.b = r.b[n:]
	return n, nil
}

// What is asked about is all of a message, or the first 64 KiB of it, however it is cut.
func TestWhatIsAskedAbout(t *testing.T) {
	for _, size := range []int{0, 1, 125, 126, headMost - 1, headMost, headMost + 1, 200_000} {
		body := bytes.Repeat([]byte("x"), size)
		for _, cut := range []int{0, 1, size / 2, size} {
			var asked int
			var whole bool
			times := 0
			in := append(masked(false, opText, body[:min(cut, size)]), masked(true, opMore, body[min(cut, size):])...)
			_ = FromPage(io.Discard, bufio.NewReader(bytes.NewReader(in)), func(m []byte, w bool) bool { asked, whole, times = len(m), w, times+1; return true })
			if times != 1 || asked != min(size, headMost) || (size < headMost) != whole && size != headMost {
				t.Errorf("%d bytes, cut at %d: asked %d times about %d, whole: %t", size, cut, times, asked, whole)
			}
		}
	}
}

func TestFramesThatAreRefused(t *testing.T) {
	with := func(b []byte, first byte) []byte { b = bytes.Clone(b); b[0] = first; return b }
	text := masked(true, opText, []byte("yes"))
	for name, in := range map[string][]byte{
		"not masked":                          plain(true, opText, []byte("yes")),
		"packed (RSV1)":                       with(text, 0xc1),
		"RSV2":                                with(text, 0xa1),
		"RSV3":                                with(text, 0x91),
		"of no kind (3)":                      with(text, 0x83),
		"of no kind (11)":                     with(text, 0x8b),
		"more of nothing":                     masked(true, opMore, []byte("yes")),
		"a message in a message":              append(masked(false, opText, []byte("ye")), text...),
		"a ping in parts":                     masked(false, 9, nil),
		"a long ping":                         masked(true, 9, make([]byte, 126)),
		"a message too long":                  frame{fin: true, op: opBinary, size: messageMost + 1, masked: true}.start(),
		"a length below nothing":              frame{fin: true, op: opBinary, size: 1 << 63, masked: true}.start(),
		"a message too long in all its parts": append(masked(false, opText, []byte("no")), frame{fin: true, op: opMore, size: messageMost - 1, masked: true}.start()...),
	} {
		var out bytes.Buffer
		err := FromPage(&out, bufio.NewReader(bytes.NewReader(in)), func(m []byte, _ bool) bool { return true })
		if !errors.Is(err, ErrFrame) {
			t.Errorf("%s: %v", name, err)
		}
		if bytes.Contains(out.Bytes(), []byte("yes")) {
			t.Errorf("%s: it went on", name)
		}
	}
	for name, in := range map[string][]byte{"masked": masked(true, opText, []byte("x")), "packed": with(plain(true, opText, []byte("x")), 0xc1)} {
		if err := ToPage(io.Discard, bufio.NewReader(bytes.NewReader(in)), "a", "b", make(chan struct{}, 1)); !errors.Is(err, ErrFrame) {
			t.Errorf("from the editor, %s: %v", name, err)
		}
	}
}

func TestToPage(t *testing.T) {
	const from, to = "https://office.example.com/cool/", "https://office-guests.example.com/s/office/ticket/cool/"
	filler := strings.Repeat("filler ", 10_000)
	video := func(at string) string {
		return `graphicselection: {"mediaUrl":"` + at + `media?a","other":"` + at + `"}` + filler + at + "end https://office.exam"
	}
	in := bytes.Join([][]byte{
		plain(true, opText, []byte("statusindicator: "+from)), // what is only text stays as it is
		plain(true, opText, []byte(video(from))),
		plain(false, opText, []byte(video(from)[:40])),
		plain(true, 9, []byte("p")),
		plain(true, opMore, []byte(video(from)[40:])),
		plain(true, opBinary, []byte("tile: "+filler+from)),
		plain(true, opText, nil),
		plain(true, opText, []byte("graphicselection: ")),
		plain(true, opClose, nil),
	}, nil)
	want := []message{{opText, "statusindicator: " + from}, {opText, video(to)}, {9, "p"}, {opText, video(to)}, {opBinary, "tile: " + filler + from},
		{opText, ""}, {opText, "graphicselection: "}, {opClose, ""}}
	for _, r := range []io.Reader{bytes.NewReader(in), &trickle{b: in}} {
		var out bytes.Buffer
		turn := make(chan struct{}, 1)
		if err := ToPage(&out, bufio.NewReaderSize(r, 4<<10), from, to, turn); err != io.EOF {
			t.Fatal(err)
		}
		if len(turn) != 0 {
			t.Error("the turn was not given back")
		}
		got := messages(t, out.Bytes(), false)
		if len(got) != len(want) {
			t.Fatalf("%d messages, want %d", len(got), len(want))
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("message %d is %.200q (%d), want %.200q (%d)", i, got[i].body, len(got[i].body), want[i].body, len(want[i].body))
			}
		}
	}
}

// Whoever takes the turn sends between two messages, never within one.
func TestSayingItIsOver(t *testing.T) {
	editor, from := io.Pipe()
	page, to := io.Pipe()
	turn := make(chan struct{}, 1)
	go func() { _ = ToPage(to, bufio.NewReader(editor), "a", "b", turn) }()
	var got bytes.Buffer
	read := make(chan struct{})
	go func() { defer close(read); _, _ = io.Copy(&got, page) }()

	_, _ = from.Write(plain(false, opText, []byte("a message ")))
	time.Sleep(20 * time.Millisecond)
	select {
	case turn <- struct{}{}:
		t.Fatal("the turn was free within a message")
	default:
	}
	_, _ = from.Write(plain(true, opMore, []byte("in two parts")))
	turn <- struct{}{}
	_, _ = to.Write(SessionOver())
	go func() { _, _ = from.Write(plain(true, opText, []byte("too late"))) }()
	time.Sleep(20 * time.Millisecond)
	to.Close()
	<-read
	all := messages(t, got.Bytes(), false)
	want := []message{{opText, "a message in two parts"}, {opText, "close: ownertermination"}, {opClose, "\x03\xe9"}}
	if len(all) != 3 || all[0] != want[0] || all[1] != want[1] || all[2] != want[2] {
		t.Fatalf("the page heard %q", all)
	}
}
