package drive

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/neonjelly-co/superit-drive/internal/index"
	"github.com/neonjelly-co/superit-drive/internal/storage"
	"github.com/neonjelly-co/superit-drive/internal/text"
)

// Errors the server tells the person about.
var (
	// ErrBusy: another change of the same name, such as an upload, is still on its way.
	ErrBusy = errors.New("something of that name is being changed right now")
	// ErrNotAFile: the item is a folder, and only a file can be downloaded on its own.
	ErrNotAFile = errors.New("not a file")
	// ErrFull: the storage has no room for the file.
	ErrFull = errors.New("the storage is full")
	// ErrCutOff: the upload ended before the whole file arrived. Nothing was stored.
	ErrCutOff = errors.New("the upload was cut off")
	// ErrChanged: the file on the storage is newer than the copy a save was made from, so replacing it would overwrite
	// a change made since. Nothing is replaced.
	ErrChanged = errors.New("the file changed since it was read")
)

// A Taken error says that something called Name is already where a file or folder was to go, and whether it is a
// folder: a file can replace a file, never a folder.
type Taken struct {
	Name   string
	Folder bool
}

func (t *Taken) Error() string { return fmt.Sprintf("something called %q is already there", t.Name) }

// MaxNameBytes is the longest name the Drive stores, in bytes of UTF-8. It is the limit of a Storage Box, of Apache's
// mod_dav and of most file systems.
const MaxNameBytes = 255

// A BadName is a name the Drive will not store. Why is written for the person who chose the name, in each language.
type BadName struct{ Why text.Message }

func (b *BadName) Error() string { return b.Why.English() }

// Why a name is not stored, as the person who chose it reads it. The interface says the same before it sends anything
// (nameProblem in web/src/names.ts, with its words in web/src/i18n).
var (
	nameNeeded  = text.M("A name is needed.", "Adj meg egy nevet.")
	nameNotText = text.M("This name is not valid text. Choose another name.", "Ez a név nem érvényes szöveg. Válassz másik nevet.")
	// TooLong is what a person is told about a name longer than MaxNameBytes.
	TooLong = text.M("This name is too long. Names can be up to 255 characters, and fewer when they have accented letters, "+
		"other alphabets or symbols. Shorten the name and try again.",
		"Ez a név túl hosszú. Egy név legfeljebb 255 karakter lehet, ékezetes betűkkel, más írásokkal vagy jelekkel kevesebb. "+
			"Rövidítsd le, és próbáld újra.")
	nameDots    = text.M("“.” and “..” cannot be used as names. Choose another name.", "A „.” és a „..” nem lehet név. Válassz másik nevet.")
	nameSlash   = text.M("A name cannot contain “/”. Choose another name.", "A név nem tartalmazhat „/” jelet. Válassz másik nevet.")
	nameControl = text.M("A name cannot contain line breaks, tabs or other control characters. Choose another name.",
		"A név nem tartalmazhat sortörést, tabulátort vagy más vezérlőkaraktert. Válassz másik nevet.")
	nameUnusable = text.M("This name cannot be used. Choose another name.", "Ez a név nem használható. Válassz másik nevet.")
	// nameRefused is for a name the storage refused (nameError).
	nameRefused = text.M("The Drive storage does not take this name. Choose another name.",
		"A Drive-tárhely nem fogadja el ezt a nevet. Válassz másik nevet.")
	nameTurns = text.M("This name holds characters that change the direction of text. Rename the file and send it again.",
		"Ebben a névben olyan karakterek vannak, amelyek megfordítják a szöveg irányát. Nevezd át a fájlt, és küldd el újra.")
)

// CheckName says whether name can be the name of a file or folder on the storage. Names are kept exactly as given
// (no change of case or Unicode form): they are the real names on the storage. The interface sends names in Unicode's
// composed form (NFC), so a name typed or chosen in one browser matches the same name from another.
func CheckName(name string) error {
	switch {
	case name == "":
		return &BadName{nameNeeded}
	case !utf8.ValidString(name):
		return &BadName{nameNotText}
	case len(name) > MaxNameBytes:
		return &BadName{TooLong}
	case name == "." || name == "..":
		return &BadName{nameDots}
	case strings.Contains(name, "/"):
		return &BadName{nameSlash}
	case strings.ContainsFunc(name, unicode.IsControl):
		return &BadName{nameControl}
	}
	return nil
}

// Existing says what an upload does when its name is taken by a file.
type Existing string

const (
	// Ask refuses with a *Taken error, so the person can be asked "replace or keep both".
	Ask Existing = ""
	// Replace puts the file that is there into the trash and stores the upload under its name. The item keeps its id:
	// it is the same file with new content.
	Replace Existing = "replace"
	// KeepBoth stores the upload under the first free name made by adding " (2)", " (3)" and so on to its own.
	KeepBoth Existing = "keep-both"
)

// An Upload is a file just stored.
type Upload struct {
	index.Item
	// Replaced is the file the upload replaced, now in the trash, or nil.
	Replaced *index.TrashItem
}

// Upload stores a new file called name in a folder of the place (nil: its top folder) and returns it as the index now
// holds it. body must hold exactly size bytes. They stream straight through to a file of their own in the uploads
// folder on the storage, in one PUT, which writes the whole file or nothing; only then is it moved into its folder. A
// cut-off upload leaves nothing in the folder.
//
// While its bytes arrive, the upload holds nothing in the place: neither the place's lock nor a claim on its name, so
// however slowly they come, the place can be deleted or handed over, and the folder and those above it renamed, moved
// or deleted meanwhile. Once the file is whole, the place is held and decide is asked: whether the person may still
// upload into the folder, on everything read again. It returns the place and the folder (nil: the top folder) as they
// are now, which is where the file goes, or the error to answer with; then nothing is stored.
//
// When the name is taken, existing decides: ask (a *Taken error before any byte is sent, or once the file is whole when
// the name was taken meanwhile), replace a file, or keep both under a new name. A folder is never replaced. Of two
// uploads of one name at once, the first to be whole is stored, and the other finds the name taken; ErrBusy when the
// name is being changed at the very moment the file is put in place. by is who uploads: a file a member replaces goes
// to the trash as put there by them; a file a guest uploads is labelled with their address.
func (d *Drive) Upload(ctx context.Context, p index.Place, folder *index.Item, name string, body io.Reader, size int64, existing Existing, by By,
	decide func(context.Context) (index.Place, *index.Item, error)) (Upload, error) {
	if err := by.checkName(name); err != nil {
		return Upload{}, err
	}
	dir, ok := folderPath(p, folder)
	if !ok {
		return Upload{}, ErrGone
	}
	file, ok := pathIn(dir, name)
	if !ok {
		return Upload{}, &BadName{nameUnusable} // CheckName refuses these first
	}
	if err := d.askFirst(ctx, file, name, existing); err != nil {
		return Upload{}, err
	}
	if err := d.makeUploadsFolder(ctx); err != nil {
		return Upload{}, err
	}

	// The upload's own length bounds it, and the person's leaving ends it; no other deadline applies.
	partial := partialOf(newUploadID())
	from := &bodyReader{r: body}
	err := d.storage.Put(ctx, partial, from, size)
	switch {
	case from.err != nil:
		d.removePartial(ctx, partial) // a storage other than Apache may keep what arrived
		return Upload{}, fmt.Errorf("%w: %w", ErrCutOff, from.err)
	case errors.Is(err, storage.ErrFull):
		return Upload{}, ErrFull
	case err != nil:
		return Upload{}, storageError(err)
	}
	up, err := d.uploadedInPlace(ctx, p, name, existing, partial, by, decide)
	if err != nil {
		d.removePartial(ctx, partial)
		return Upload{}, err
	}
	return up, nil
}

// uploadedInPlace decides on a whole upload in one request again, holding the place, and moves it into the folder as
// it is now, under name, claiming the name there for as long as that takes.
func (d *Drive) uploadedInPlace(ctx context.Context, p index.Place, name string, existing Existing, partial string, by By,
	decide func(context.Context) (index.Place, *index.Item, error)) (Upload, error) {
	leave, err := d.inPlace(ctx, p)
	if err != nil {
		return Upload{}, err
	}
	defer leave()
	p, folder, err := decide(ctx)
	if err != nil {
		return Upload{}, err
	}
	dir, ok := folderPath(p, folder)
	if !ok {
		return Upload{}, ErrGone
	}
	file, ok := pathIn(dir, name)
	if !ok {
		return Upload{}, &BadName{nameUnusable}
	}
	release, ok := d.claim(file)
	if !ok {
		return Upload{}, ErrBusy
	}
	defer release()
	return d.settle(ctx, p, folder, dir, name, existing, partial, by)
}

// Look says what the storage has of the file it now: its name, length and the time it was changed.
func (d *Drive) Look(ctx context.Context, p index.Place, it index.Item) (index.Seen, error) {
	file, ok := itemPath(p, it)
	if !ok {
		return index.Seen{}, ErrGone
	}
	ctx, cancel := context.WithTimeout(ctx, storageTimeout)
	defer cancel()
	there, err := d.storage.Stat(ctx, file)
	switch {
	case errors.Is(err, storage.ErrNotFound):
		return index.Seen{}, ErrGone
	case err != nil:
		return index.Seen{}, storageError(err)
	case there.Folder:
		return index.Seen{}, ErrNotAFile
	}
	return index.Seen{Name: it.Name, Size: there.Size, Changed: there.Changed}, nil
}

// Beside is the name for a copy of the file called name that says in brackets what is special about it: "Plan
// (old).pdf" for "Plan.pdf" and "old".
func Beside(name, what string) string { return suffixed(name, " ("+what+")", false) }

// removePartial removes an upload's file from the uploads folder, after an upload that did not end in its folder.
func (d *Drive) removePartial(ctx context.Context, partial string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storageTimeout)
	defer cancel()
	if err := d.storage.Delete(ctx, partial); err != nil && !errors.Is(err, storage.ErrNotFound) {
		d.log.Warn("an upload's file could not be removed from the uploads folder; it is removed within a day", "file", partial, "error", err)
	}
}

// freeName finds a name in the folder at dir that nothing on the storage or in flight uses: name with " (2)", " (3)"
// and so on added before its extension (at the end, for a folder), and holds it until release is called. It asks the
// storage about each name in turn, rather than list the folder, which can hold any number of things.
func (d *Drive) freeName(ctx context.Context, dir, name string, folder bool) (free string, release func(), err error) {
	for n := 2; n < 1000; n++ {
		candidate := numbered(name, n, folder)
		p, ok := pathIn(dir, candidate)
		if !ok {
			continue
		}
		release, ok := d.claim(p)
		if !ok {
			continue
		}
		sctx, cancel := context.WithTimeout(ctx, storageTimeout)
		_, err := d.storage.Stat(sctx, p)
		cancel()
		switch {
		case errors.Is(err, storage.ErrNotFound):
			return candidate, release, nil
		case err != nil:
			release()
			return "", nil, d.nameError(err, candidate)
		}
		release()
	}
	return "", nil, &Taken{Name: name, Folder: folder}
}

// numberedSuffix is a number in brackets at the end of a name's stem, as numbered adds it: "Report (2)".
var numberedSuffix = regexp.MustCompile(` \(([1-9][0-9]{0,2})\)$`)

// numbered is name with " (n)" added: before the extension of a file ("Report.pdf" → "Report (2).pdf"), at the end of
// a folder's name or of a file name without one (".bashrc" → ".bashrc (2)"). A number numbered added before is
// replaced rather than added to ("Report (2).pdf" → "Report (3).pdf"); larger numbers, such as a year, stay. The
// stem is shortened when the result would be longer than MaxNameBytes.
func numbered(name string, n int, folder bool) string {
	return suffixed(name, " ("+strconv.Itoa(n)+")", folder)
}

// suffixed is name with suffix added where numbered adds its number, in place of a number numbered added before.
func suffixed(name, suffix string, folder bool) string {
	stem, ext := name, ""
	if i := strings.LastIndexByte(name, '.'); !folder && i > 0 {
		stem, ext = name[:i], name[i:]
	}
	stem = numberedSuffix.ReplaceAllString(stem, "")
	if len(suffix)+len(ext) >= MaxNameBytes {
		stem, ext = stem+ext, "" // an extension too long to keep whole is part of the name
	}
	for len(stem)+len(suffix)+len(ext) > MaxNameBytes {
		_, size := utf8.DecodeLastRuneInString(stem)
		stem = stem[:len(stem)-size]
	}
	return stem + suffix + ext
}

// Save replaces the contents of the file it with body (exactly size bytes), keeping the item: its id, name, grants and
// links stay. The bytes go to the uploads folder first, as an upload's do; then the place is held, decide is asked
// again, and the file is replaced on the storage in one MOVE. unchanged is the file's changed time as the editor last
// read it: when the storage holds a newer one, it is ErrChanged and nothing is replaced. The old bytes are not kept.
func (d *Drive) Save(ctx context.Context, p index.Place, it index.Item, body io.Reader, size int64, unchanged time.Time,
	by By, decide func(context.Context) (index.Place, index.Item, error)) (index.Item, error) {
	if it.Folder {
		return index.Item{}, ErrNotAFile
	}
	if _, ok := itemPath(p, it); !ok {
		return index.Item{}, ErrGone
	}
	if err := d.makeUploadsFolder(ctx); err != nil {
		return index.Item{}, err
	}
	partial := partialOf(newUploadID())
	from := &bodyReader{r: body}
	err := d.storage.Put(ctx, partial, from, size)
	switch {
	case from.err != nil:
		d.removePartial(ctx, partial)
		return index.Item{}, fmt.Errorf("%w: %w", ErrCutOff, from.err)
	case errors.Is(err, storage.ErrFull):
		return index.Item{}, ErrFull
	case err != nil:
		return index.Item{}, storageError(err)
	}
	saved, err := d.savedInPlace(ctx, p, it, partial, unchanged, by, decide)
	if err != nil {
		d.removePartial(ctx, partial)
		return index.Item{}, err
	}
	return saved, nil
}

// savedInPlace decides on a whole save again, holding the place, and replaces the file as it is now. by is who saves;
// a save does not relabel the item.
func (d *Drive) savedInPlace(ctx context.Context, p index.Place, it index.Item, partial string, unchanged time.Time, _ By,
	decide func(context.Context) (index.Place, index.Item, error)) (index.Item, error) {
	leave, err := d.inPlace(ctx, p)
	if err != nil {
		return index.Item{}, err
	}
	defer leave()
	p, it, err = decide(ctx)
	if err != nil {
		return index.Item{}, err
	}
	if it.Folder {
		return index.Item{}, ErrNotAFile
	}
	file, ok := itemPath(p, it)
	if !ok {
		return index.Item{}, ErrGone
	}
	release, ok := d.claim(file)
	if !ok {
		return index.Item{}, ErrBusy
	}
	defer release()

	sctx, cancel := context.WithTimeout(ctx, storageTimeout)
	there, err := d.storage.Stat(sctx, file)
	cancel()
	switch {
	case errors.Is(err, storage.ErrNotFound):
		return index.Item{}, ErrGone
	case err != nil:
		return index.Item{}, storageError(err)
	case there.Folder:
		return index.Item{}, ErrNotAFile
	case !there.Changed.UTC().Truncate(time.Second).Equal(unchanged.UTC().Truncate(time.Second)):
		return index.Item{}, ErrChanged
	}

	// From here the person hanging up changes nothing: the storage may have replaced the file by the time the Drive
	// hears of it.
	ctx = context.WithoutCancel(ctx)
	if err := d.replaceOnStorage(ctx, partial, file); err != nil {
		switch {
		case errors.Is(err, storage.ErrNotFound):
			return index.Item{}, ErrGone
		case errors.Is(err, storage.ErrFull):
			return index.Item{}, ErrFull
		case errors.Is(err, storage.ErrExists):
			return index.Item{}, ErrNotAFile
		}
		return index.Item{}, storageError(err)
	}

	seen := index.Seen{Name: it.Name, Size: there.Size, Changed: d.now().UTC()}
	sctx, cancel = context.WithTimeout(ctx, storageTimeout)
	if e, err := d.storage.Stat(sctx, file); err == nil && !e.Folder {
		seen.Size, seen.Changed = e.Size, e.Changed
	}
	cancel()
	d.changed(folderKey{p.ID, it.ParentID})
	var out index.Item
	err = d.recorded(func() (err error) {
		out, err = d.index.SetFileSeen(ctx, p.ID, it.ID, seen.Size, seen.Changed)
		return err
	})
	if errors.Is(err, index.ErrNoItem) {
		return index.Item{}, ErrGone
	}
	return out, err
}

// replaceOnStorage moves from onto to, replacing a file there. When the storage gives no answer, both ends are looked
// at, as a move is: the file at to and no longer at from was replaced.
func (d *Drive) replaceOnStorage(ctx context.Context, from, to string) error {
	asked := ctx
	ctx, cancel := context.WithTimeout(ctx, storageTimeout)
	defer cancel()
	err := d.storage.Replace(ctx, from, to)
	var status *storage.StatusError
	if errors.As(err, &status) {
		if e, serr := d.storage.Stat(ctx, path.Dir(to)); errors.Is(serr, storage.ErrNotFound) || (serr == nil && !e.Folder) {
			return fmt.Errorf("%w (the folder it was going into is missing)", storage.ErrNotFound)
		}
	}
	if err == nil || status != nil || errors.Is(err, storage.ErrExists) || errors.Is(err, storage.ErrNotFound) || errors.Is(err, storage.ErrFull) {
		return err
	}
	look, done := context.WithTimeout(context.WithoutCancel(asked), storageTimeout)
	defer done()
	if _, there := d.storage.Stat(look, to); there == nil {
		if _, left := d.storage.Stat(look, from); errors.Is(left, storage.ErrNotFound) {
			return nil
		}
	}
	return &unsureMove{err: err}
}

// bodyReader keeps the first error reading an upload's body, so a person's dropped connection is told apart from
// the storage failing.
type bodyReader struct {
	r   io.Reader
	err error
}

func (b *bodyReader) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err != nil && err != io.EOF && b.err == nil {
		b.err = err
	}
	return n, err
}

// A NoSuchRange error says that the part of a file a download asked for starts after its end. Size is the file's
// size, or -1 when the storage could not say.
type NoSuchRange struct{ Size int64 }

func (n *NoSuchRange) Error() string { return "the part asked for starts after the end of the file" }

// Download starts reading the file item in the place: whole when r is nil, or the part r asks for, unless ifRange (the
// If-Range a browser sent, or "") says the browser's copy is of an older version of the file; then it is read whole.
// Close its Body when done. A part that starts after the file's end is a *NoSuchRange error.
func (d *Drive) Download(ctx context.Context, p index.Place, it index.Item, r *storage.Range, ifRange string) (*storage.Reading, error) {
	if it.Folder {
		return nil, ErrNotAFile
	}
	file, ok := itemPath(p, it)
	if !ok {
		return nil, ErrGone
	}
	f, err := d.storage.Read(ctx, file, r, ifRange)
	switch {
	case errors.Is(err, storage.ErrNotFound):
		// Gone from the storage: its folder is looked at, which hides it from the list.
		var in *index.Item
		if len(it.Above) > 0 {
			in = &it.Above[len(it.Above)-1]
		}
		d.Recheck(p, in)
		return nil, ErrGone
	case errors.Is(err, storage.ErrNoSuchRange):
		size := int64(-1)
		sctx, cancel := context.WithTimeout(ctx, storageTimeout)
		defer cancel()
		if e, err := d.storage.Stat(sctx, file); err == nil && !e.Folder {
			size = e.Size
		}
		return nil, &NoSuchRange{Size: size}
	}
	return f, storageError(err)
}
