package drawings

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"hash"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// A line is the history of a drawing as its rooms wrote it, one after the other: a name that stays the same from room
// to room, also when the Drive starts again, for as long as each room reads the very bytes that the last one wrote.
// When it reads others, something else has written the file, and a new line begins.
//
// A page keeps the line it opened. When it was away, and comes back to another one, it neither sends what it has into
// the drawing that is there now, nor takes what is missing in it for deleted: the two have nothing to do with each
// other.
//
// Each drawing's is in a small file of its own in the data folder. When it is lost, a new line begins, and whoever was
// away with changes is asked to download them.
type lines struct{ dir string }

// lineKept is how long the line of a drawing that nobody opens is kept.
const lineKept = 180 * 24 * time.Hour

type line struct {
	Line string `json:"line"`
	// Sums are the file's as it was last written, or as it was and as it is about to be, while nobody knows which.
	Sums []string `json:"sums"`
}

type sum = [sha256.Size]byte

func (l lines) path(key Key) string {
	return filepath.Join(l.dir, strconv.FormatInt(key.Place, 10)+"-"+strconv.FormatInt(key.Item, 10))
}

// of is the line that a drawing belongs to whose file has the sum now.
func (l lines) of(key Key, now sum) (string, error) {
	var had line
	if b, err := os.ReadFile(l.path(key)); err == nil {
		_ = json.Unmarshal(b, &had)
	}
	name := rand.Text()
	for _, s := range had.Sums {
		if s == hex.EncodeToString(now[:]) && had.Line != "" {
			name = had.Line
		}
	}
	return name, l.write(key, name, now)
}

// write notes that the drawing's file has one of the sums.
func (l lines) write(key Key, name string, sums ...sum) error {
	at := line{Line: name}
	for _, s := range sums {
		at.Sums = append(at.Sums, hex.EncodeToString(s[:]))
	}
	b, err := json.Marshal(at)
	if err != nil {
		return err
	}
	next := l.path(key) + ".next"
	if err := os.WriteFile(next, b, 0o600); err != nil {
		return err
	}
	return os.Rename(next, l.path(key))
}

// tidy removes the lines that no room has written for lineKept.
func (l lines) tidy() error {
	if err := os.MkdirAll(l.dir, 0o700); err != nil {
		return err
	}
	files, err := os.ReadDir(l.dir)
	if err != nil {
		return err
	}
	for _, f := range files {
		if info, err := f.Info(); err == nil && time.Since(info.ModTime()) > lineKept {
			_ = os.Remove(filepath.Join(l.dir, f.Name()))
		}
	}
	return nil
}

// summed is a reader that counts and sums what is read, and calls whole, if there is any, when size bytes were: before
// whoever reads them can be done with them.
type summed struct {
	r     io.Reader
	n     int64
	hash  hash.Hash
	size  int64
	whole func(sum)
}

func newSummed(r io.Reader, size int64, whole func(sum)) *summed {
	return &summed{r: r, hash: sha256.New(), size: size, whole: whole}
}

func (s *summed) sum() sum { return sum(s.hash.Sum(nil)) }

func (s *summed) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	_, _ = s.hash.Write(p[:n])
	if s.n += int64(n); s.whole != nil && s.n == s.size {
		s.whole(s.sum())
		s.whole = nil
	}
	return n, err
}
