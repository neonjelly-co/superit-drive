package drawings

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

// Why a file could not be opened as a drawing.
var (
	// ErrDamaged: it is not a drawing, or only a part of one.
	ErrDamaged = errors.New("the file is not a whole drawing")
	// ErrTooLarge: it is larger than a drawing may be.
	ErrTooLarge = errors.New("the drawing is too large")
)

// drawing is what is in an .excalidraw file, as a room holds it: its elements in memory, its images on disk, and
// everything else in the file as it came.
//
//	{"type": "excalidraw", "version": 2, "source": …, "elements": […], "appState": {…}, "files": {"<id>": {…}}}
type drawing struct {
	elements map[string]*element
	images   map[string]*image
	// settings is appState: how the drawing is shown (settingsShared of it), and whatever else its file has there.
	settings []field
	// rest is everything else at the file's top, such as version and source.
	rest []field
	// memory is about what the elements take, and disk what the images do.
	memory, disk int64
}

// field is one key of an object with its value, as written.
type field struct {
	key string
	raw []byte
}

func setField(in []field, key string, raw []byte) []field {
	for i := range in {
		if in[i].key == key {
			in[i].raw = raw
			return in
		}
	}
	return append(in, field{key, raw})
}

// image is one entry of a drawing's "files", in a file of its own on the Drive's disk as it is written in the drawing:
//
//	{"mimeType": "image/png", "id": "…", "dataURL": "data:image/png;base64,…", "created": …, "lastRetrieved": …}
type image struct {
	id   string
	path string
	size int64
	// shown is false for what is no image a browser may be given (see readImage). It stays in the file, and is sent to
	// nobody.
	shown bool
}

// imageKinds are the images that Excalidraw shows. An SVG is one: a browser shows it as an image, in which no script
// runs and which loads nothing.
var imageKinds = []string{"image/png", "image/jpeg", "image/svg+xml", "image/gif", "image/webp", "image/bmp", "image/x-icon", "image/avif",
	"image/jfif"}

const (
	// maxAround is how much a file may hold in all of its settings and other fields.
	maxAround = 256 << 10
	// around is what of an image's entry is not its data.
	around = 4 << 10
)

// readImage reads the next value, an entry of "files", into a file of its own in dir. Its data is copied as it comes.
func readImage(s *scanner, dir string, most int64) (*image, error) {
	f, err := os.CreateTemp(dir, "image-*")
	if err != nil {
		return nil, &diskError{err}
	}
	img := &image{path: f.Name()}
	out := bufio.NewWriterSize(&synced{f: f}, 16<<10)
	to := &counted{to: out, left: most}
	var id, kind, data []byte
	sep := byte('{')
	err = s.object(func(key string) error {
		name, err := json.Marshal(key)
		if err != nil {
			return err
		}
		if err := errors.Join(to.WriteByte(sep), second(to.Write(name)), to.WriteByte(':')); err != nil {
			return err
		}
		sep = ','
		head := &start{to: to, head: make([]byte, 0, maxID+2)}
		if err := s.value(head); err != nil {
			return err
		}
		switch key {
		case "id":
			id = head.head
		case "mimeType":
			kind = head.head
		case "dataURL":
			data = head.head
		}
		return nil
	})
	if err == nil && sep == '{' {
		err = to.WriteByte('{')
	}
	if err == nil {
		err = to.WriteByte('}')
	}
	if err == nil {
		if err = out.Flush(); err != nil {
			err = &diskError{err}
		}
	}
	if cerr := f.Close(); err == nil && cerr != nil {
		err = &diskError{cerr}
	}
	if err != nil {
		img.remove()
		return nil, err
	}
	img.size = to.n
	var mime string
	_ = json.Unmarshal(id, &img.id)
	_ = json.Unmarshal(kind, &mime)
	// Only what is in the entry itself, never an address to load: a browser would tell that address who looks.
	img.shown = img.id != "" && len(img.id) <= maxID && slices.Contains(imageKinds, mime) && strings.HasPrefix(string(data), `"data:image/`)
	return img, nil
}

func (i *image) remove() { _ = os.Remove(i.path) }

// synced writes a file so that never much of it is only in the page cache: the kernel counts that as the container's
// memory, and cannot take it back before it is on the disk.
type synced struct {
	f *os.File
	n int
}

const syncEvery = 1 << 20

func (s *synced) Write(b []byte) (int, error) {
	n, err := s.f.Write(b)
	if s.n += n; err == nil && s.n >= syncEvery {
		s.n, err = 0, s.f.Sync()
	}
	return n, err
}

func second(_ int, err error) error { return err }

// diskError is the Drive's own disk failing: nothing is wrong with what was read.
type diskError struct{ err error }

func (d *diskError) Error() string { return "the Drive's disk: " + d.err.Error() }
func (d *diskError) Unwrap() error { return d.err }

// counted counts what goes through it, of which it takes at most left bytes.
type counted struct {
	to      sink
	n, left int64
}

func (c *counted) take(n int) error {
	if c.n+int64(n) > c.left {
		return errTooLong
	}
	c.n += int64(n)
	return nil
}

func (c *counted) wrote(err error) error {
	if err != nil {
		return &diskError{err}
	}
	return nil
}

func (c *counted) Write(p []byte) (int, error) {
	if err := c.take(len(p)); err != nil {
		return 0, err
	}
	n, err := c.to.Write(p)
	return n, c.wrote(err)
}

func (c *counted) WriteByte(b byte) error {
	if err := c.take(1); err != nil {
		return err
	}
	return c.wrote(c.to.WriteByte(b))
}

func (c *counted) WriteString(p string) (int, error) { return c.Write([]byte(p)) }

// sourceError is the storage failing while a file is read from it: nothing is known of the drawing.
type sourceError struct{ err error }

func (s *sourceError) Error() string { return "reading the drawing: " + s.err.Error() }
func (s *sourceError) Unwrap() error { return s.err }

// source is a file being read. It tells its own failures from the drawing's, and ends a file longer than left.
type source struct {
	r    io.Reader
	left int64
}

func (s *source) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if s.left -= int64(n); s.left < 0 {
		return 0, ErrTooLarge
	}
	if err != nil && err != io.EOF {
		return n, &sourceError{err}
	}
	return n, err
}

// readDrawing reads a drawing's file: its elements into memory, its images into files in dir. It returns ErrDamaged or
// ErrTooLarge for one that is no drawing or more than lim allows; of anything it read then, nothing is left.
//
// Every element it returns has an id of its own and a valid index, in the order the file has them, because everything
// after this counts on both, and no Excalidraw that opens the file then has to make up ids or indices of its own.
func readDrawing(r io.Reader, dir string, lim Limits) (d *drawing, err error) {
	d = &drawing{elements: map[string]*element{}, images: map[string]*image{}}
	defer func() {
		if err != nil {
			d.remove()
			d = nil
			var disk *diskError
			var src *sourceError
			switch {
			case errors.Is(err, errTooLong):
				err = ErrTooLarge
			case errors.Is(err, ErrTooLarge), errors.As(err, &disk), errors.As(err, &src):
			default:
				err = fmt.Errorf("%w: %w", ErrDamaged, err)
			}
		}
	}()
	s := newScanner(&source{r: r, left: lim.File})
	var order []*element
	var kind string
	seen := map[string]bool{}
	left := maxAround
	small := func() ([]byte, error) {
		raw, err := s.raw(left)
		left -= len(raw)
		return raw, err
	}
	err = s.object(func(key string) error {
		if seen[key] {
			return notJSON("%q twice", key)
		}
		seen[key] = true
		if len(seen) > 100 {
			return errTooLong
		}
		switch key {
		case "type":
			raw, err := small()
			if err != nil {
				return err
			}
			_ = json.Unmarshal(raw, &kind)
			return nil
		case "elements":
			return s.array(func() error {
				e, _, err := readElement(s, int(lim.Memory))
				if err != nil {
					return err
				}
				d.memory += e.size()
				if d.memory > lim.Memory || len(order) == lim.Elements {
					return errTooLong
				}
				order = append(order, e)
				return nil
			})
		case "appState", "files":
			if b, err := s.peek(); err != nil {
				return err
			} else if b == 'n' { // null is as good as none
				return s.value(nowhere{})
			}
			if key == "appState" {
				return s.object(func(key string) error {
					raw, err := small()
					d.settings = setField(d.settings, key, raw)
					return err
				})
			}
			return s.object(func(key string) error {
				img, err := readImage(s, dir, lim.File)
				if err != nil {
					return err
				}
				img.shown = img.shown && img.id == key
				img.id = key
				if old := d.images[key]; old != nil {
					d.drop(old)
				}
				d.images[key] = img
				d.disk += img.size
				return nil
			})
		}
		raw, err := small()
		d.rest = append(d.rest, field{key, raw})
		return err
	})
	if err == nil {
		err = s.end()
	}
	if err != nil {
		return d, err
	}
	if kind != "excalidraw" || !seen["elements"] {
		return d, errors.New("it does not say that it is one")
	}
	return d, d.arrange(order)
}

// arrange puts elements read from a file in the drawing, with ids and indices put right.
func (d *drawing) arrange(order []*element) error {
	last, sorted := "", true
	for _, e := range order {
		sorted = sorted && validIndex(e.index) && e.index > last
		last = e.index
	}
	index := "a0"
	for _, e := range order {
		if e.id == "" || d.elements[e.id] != nil {
			if err := e.set("id", newID()); err != nil {
				return err
			}
		}
		if e.version == 0 {
			e.version = 1 // as Excalidraw takes one without
		}
		if !sorted {
			if err := e.set("index", index); err != nil {
				return err
			}
			index = nextWhole(index)
		}
		d.elements[e.id] = e
	}
	return nil
}

func (d *drawing) drop(img *image) {
	delete(d.images, img.id)
	d.disk -= img.size
	img.remove()
}

// remove takes the images off the disk.
func (d *drawing) remove() {
	for _, img := range d.images {
		img.remove()
	}
	clear(d.images)
}

// copied is a drawing as it was at one moment, to be written to its file: what Excalidraw itself would save, so without
// the elements that were deleted, and without the images that none of the others shows. It holds the same text the room
// does, so it costs little.
type copied struct {
	// size is how long the file is.
	size int64
	// parts starts the file from its beginning: each call of what it returns gives the next piece.
	parts func() func() (part, bool)
}

// part is a piece of the file: text, or an image's file.
type part struct {
	text []byte
	img  *image
}

// copy is the drawing as it is now. What it returns stays as it is while the drawing goes on being changed.
func (d *drawing) copy() copied {
	elements := make([]*element, 0, len(d.elements))
	for _, e := range d.elements {
		if !e.deleted {
			elements = append(elements, e)
		}
	}
	inOrder(elements)
	var images []*image
	used := map[string]bool{}
	for _, e := range elements {
		if img := d.images[e.image]; img != nil && !used[img.id] {
			used[img.id] = true
			images = append(images, img)
		}
	}
	comma := []byte(",")
	var head, foot bytes.Buffer
	head.WriteString(`{"type":"excalidraw"`)
	for _, f := range d.rest {
		head.WriteByte(',')
		writeField(&head, f)
	}
	head.WriteString(`,"elements":[`)
	foot.WriteString(`],"appState":{`)
	for i, f := range d.settings {
		if i > 0 {
			foot.WriteByte(',')
		}
		writeField(&foot, f)
	}
	foot.WriteString(`},"files":{`)

	keys := make([][]byte, len(images))
	size := int64(head.Len() + foot.Len() + 2)
	for i, e := range elements {
		size += int64(len(e.raw))
		if i > 0 {
			size++
		}
	}
	for i, img := range images {
		name, _ := json.Marshal(img.id)
		keys[i] = append(name, ':')
		if i > 0 {
			keys[i] = append([]byte(","), keys[i]...)
		}
		size += int64(len(keys[i])) + img.size
	}

	// The pieces are made one by one as they are read: head, element, comma, element, …, foot, key, image, …, end.
	total := 2*len(elements) + 2*len(images) + 3
	piece := func(i int) part {
		if i == 0 {
			return part{text: head.Bytes()}
		}
		if i--; i < 2*len(elements) {
			switch {
			case i%2 == 1:
				return part{text: elements[i/2].raw}
			case i == 0:
				return part{}
			}
			return part{text: comma}
		}
		if i -= 2 * len(elements); i == 0 {
			return part{text: foot.Bytes()}
		}
		if i--; i < 2*len(images) {
			if i%2 == 0 {
				return part{text: keys[i/2]}
			}
			return part{img: images[i/2]}
		}
		return part{text: []byte("}}")}
	}
	return copied{size: size, parts: func() func() (part, bool) {
		at := 0
		return func() (part, bool) {
			if at == total {
				return part{}, false
			}
			at++
			return piece(at - 1), true
		}
	}}
}

func writeField(to *bytes.Buffer, f field) {
	name, _ := json.Marshal(f.key)
	to.Write(name)
	to.WriteByte(':')
	to.Write(f.raw)
}

// inOrder sorts elements as they lie, the lowest first: by their indices, and of the same index by id, as Excalidraw
// does.
func inOrder(elements []*element) {
	slices.SortFunc(elements, func(a, b *element) int { return cmp.Or(strings.Compare(a.index, b.index), strings.Compare(a.id, b.id)) })
}

// reader reads it as one file, from the beginning. Close it when done.
func (c copied) reader() io.ReadCloser { return &copyReader{next: c.parts()} }

type copyReader struct {
	next func() (part, bool)
	text []byte
	file *os.File
}

func (c *copyReader) Read(p []byte) (int, error) {
	for {
		if len(c.text) > 0 {
			n := copy(p, c.text)
			c.text = c.text[n:]
			return n, nil
		}
		if c.file != nil {
			n, err := c.file.Read(p)
			if err == io.EOF {
				err = c.Close()
			}
			if n > 0 || err != nil {
				return n, err
			}
			continue
		}
		next, ok := c.next()
		if !ok {
			return 0, io.EOF
		}
		c.text = next.text
		if next.img != nil {
			f, err := os.Open(next.img.path)
			if err != nil {
				return 0, &diskError{err}
			}
			c.file = f
		}
	}
}

func (c *copyReader) Close() error {
	if c.file == nil {
		return nil
	}
	err := c.file.Close()
	c.file = nil
	return err
}
