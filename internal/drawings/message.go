package drawings

import (
	"bufio"
	"encoding/json"
	"io"
	"math"
	"regexp"
	"sync"
)

// What goes over the connection. A text message is one JSON object with a "type"; a binary message is one image, as
// the JSON object that an .excalidraw file has for it in "files". Either side leaves out what it does not know: a
// message of another type, or more fields in one.
//
// From the Drive:
//
//	{"type": "open", "may": "change" | "view" | "watch", "name": "Plan.excalidraw", "line": "<name>", "elements": […], "appState": {…},
//	 "images": ["<id>", …], "limits": {"message": 1048576, "image": 8388608}}
//	      the drawing as it is: once, first of all. images are those the Drive has. "watch" is to view as an outsider:
//	      nobody is told where they point or what they select, and nobody follows them.
//	{"type": "change", "elements": […], "appState": {…}}
//	      what others changed since: whole elements, to be merged. Any number of changes to one come as its last.
//	{"type": "taken", "n": 7, "refused": [{"id": "…", "why": "full" | "invalid" | "view"}]}
//	      every change up to number 7 was dealt with. A refused element is not in the drawing, and will not be saved.
//	      "view": this person may only watch, and no longer did when it came. Without an id it is the settings.
//	{"type": "image", "why": ""}
//	      the next image sent was taken, or why not: "full", "invalid" or "failed". One for each, in their order.
//	{"type": "save", "state": "saved" | "waiting" | "failed", "why": "full" | "busy" | "storage" | "no-access"}
//	      whether the file holds everything that was taken. After "failed" the Drive goes on trying.
//	{"type": "may", "may": "view" | "watch"}
//	      from now on this person can only look.
//	{"type": "want", "images": ["<id>", …]}
//	      images that elements from this browser show, and the Drive does not have. The browser sends those it has.
//	{"type": "people", "you": 4, "people": [{"id": 4, "who": 1, "name": "Réka Kovács", "watches": true}, …]}
//	      everyone who has the drawing open, this browser included, whenever that changes. id is a window's, who the
//	      person's, who may have several: numbers of this room, that say nothing anywhere else. A name is the one the
//	      Drive has for the person, or one it made up in this browser's language, and never an email address. watches is
//	      there for whoever may only "watch".
//	{"type": "pointers", "pointers": [{"id": 5, "x": 10.5, "y": -3, "tool": "laser", "down": true, "selected": ["<id>", …]}, …]}
//	      where others point now, in the drawing, and what they have selected when that is another than before. Without
//	      x and y they point nowhere.
//	{"type": "followed", "yes": true}
//	      whether anybody follows this window from now on. Only while somebody does, it says what part of the drawing it
//	      shows.
//	{"type": "view", "id": 5, "x": -10, "y": 0, "width": 1280, "height": 800}
//	      the part of the drawing that the window this one follows shows now.
//	{"type": "unfollowed", "id": 5}
//	      this window does not follow that one any more, because that one now follows it, or somebody who does: they
//	      would move each other. Whoever asked last follows.
//	{"type": "name", "name": "Plan 2.excalidraw"}
//	      the file was renamed.
//	{"type": "closed", "why": …, "copy": "Plan (conflict 2026-01-31 15:04).excalidraw", "copyWhy": …}
//	      the last one, before the Drive ends the connection: one of the Reasons, which it also gives as it closes. When
//	      the file was replaced, copy is the file beside it that has everything the Drive took. It is not there when
//	      nothing had been drawn since the drawing was opened, or, with copyWhy, when it could not be saved: "no-access"
//	      when nobody in the drawing may put a file there; anything else as for a save, and the Drive goes on trying.
//	an image (binary), that was asked for.
//
// From a browser:
//
//	{"type": "change", "n": 7, "elements": […], "appState": {…}}
//	      whole elements that changed, the deleted ones with isDeleted, under a number that only goes up; and what
//	      changed of the drawing's settings. An element's image is sent before it, so that the drawing never has an
//	      element whose image is not here.
//	{"type": "want", "images": ["<id>", …]}
//	      images to be sent: at once those that are here, and any other when it comes.
//	{"type": "pointer", "x": 10.5, "y": -3, "tool": "pointer" | "laser", "down": false, "selected": ["<id>", …]}
//	      where this person points, or nowhere without x and y, and what they have selected when that is another than
//	      before. It is told to the others, and never saved.
//	{"type": "follow", "id": 5}
//	      this window follows another from now on, or none, without an id.
//	{"type": "view", "x": -10, "y": 0, "width": 1280, "height": 800}
//	      the part of the drawing that this window shows, while somebody follows it.
//	{"type": "got", "of": "change" | "pointers" | "view"}
//	      the last "change" (or "open"), "pointers" or "view" is dealt with. The Drive sends the next one only then, with
//	      everything since: so a slow line gets less, and not later and later. A browser may take its time over it.
//	an image (binary).

// Reason is why a session ended, or did not begin.
type Reason string

const (
	// NoAccess: the person may no longer open the drawing.
	NoAccess Reason = "no-access"
	// Gone: the file is in the trash, or nowhere.
	Gone Reason = "gone"
	// Replaced: the file was changed outside its room, so the room does not write to it any more.
	Replaced Reason = "replaced"
	// Damaged: the file is no drawing. Large: it is more than the Drive opens.
	Damaged Reason = "damaged"
	Large   Reason = "too-large"
	// Busy: as many drawings are open as the Drive has room for.
	Busy Reason = "busy"
	// Storage: the storage did not give the file.
	Storage Reason = "storage"
	// Restarting: the Drive stops. It is back in a moment.
	Restarting Reason = "restarting"
	// Broken: something went wrong in the Drive.
	Broken Reason = "broken"
	// BadMessage: the browser sent what no page of the Drive sends.
	BadMessage Reason = "bad-message"
)

// Why something was not taken.
const (
	whyFull    = "full"
	whyInvalid = "invalid"
	whyFailed  = "failed"
	whyView    = "view"
)

type refusal struct {
	ID  string `json:"id"`
	Why string `json:"why"`
}

// fromBrowser is a text message from a browser.
type fromBrowser struct {
	kind     string
	n        int64
	id       int64
	elements []*element
	refused  []refusal
	settings []field
	images   []string
	of       string
	at       *pointer
	view     *view
	selected *[]string
}

// pointer is where somebody points.
type pointer struct {
	X    float64 `json:"x"`
	Y    float64 `json:"y"`
	Tool string  `json:"tool"`
	Down bool    `json:"down"`
}

type pointerOut struct {
	ID int64 `json:"id"`
	*pointer
	Selected *[]string `json:"selected,omitempty"`
}

// view is the part of the drawing that a window shows.
type view struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

type viewOut struct {
	Type string `json:"type"`
	ID   int64  `json:"id"`
	*view
}

type personOut struct {
	ID      int64  `json:"id"`
	Who     int64  `json:"who"`
	Name    string `json:"name"`
	Watches bool   `json:"watches,omitempty"`
}

const (
	// maxWants is how many images one message asks for.
	maxWants = 10_000
	// maxSelected is how many elements somebody's selection may have to be told to others. A browser tells none of a
	// larger one.
	maxSelected = 200
	// farthest is as far from the middle as anybody points or looks.
	farthest = 1e9
)

// readMessage reads a text message. An element that may not go into the drawing is in refused; anything that is not
// such a message at all is an error.
func readMessage(b []byte) (*fromBrowser, error) {
	m := &fromBrowser{}
	var x, y, width, height *float64
	at := pointer{Tool: "pointer"}
	s := scanText(b)
	word := func(to any) error {
		raw, err := s.raw(maxKey)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(raw, to); err != nil {
			return notJSON("%v", err)
		}
		return nil
	}
	err := s.object(func(key string) error {
		switch key {
		case "type":
			return word(&m.kind)
		case "n":
			return word(&m.n)
		case "id":
			return word(&m.id)
		case "of":
			return word(&m.of)
		case "x":
			return word(&x)
		case "y":
			return word(&y)
		case "width":
			return word(&width)
		case "height":
			return word(&height)
		case "down":
			return word(&at.Down)
		case "tool":
			var tool string
			err := word(&tool)
			if tool == "laser" {
				at.Tool = tool
			}
			return err
		case "selected":
			ids := []string{}
			m.selected = &ids
			return s.array(func() error {
				var id string
				if err := word(&id); err != nil {
					return err
				}
				if len(ids) == maxSelected || len(id) > maxID {
					return errTooLong
				}
				ids = append(ids, id)
				return nil
			})
		case "elements":
			return s.array(func() error {
				e, f, err := readElement(s, len(b))
				if err != nil {
					return err
				}
				if err := checkChange(e, f); err != nil {
					m.refused = append(m.refused, refusal{e.id, whyInvalid})
					return nil
				}
				m.elements = append(m.elements, e)
				return nil
			})
		case "appState":
			return s.object(func(key string) error {
				raw, err := s.raw(len(b))
				if err != nil {
					return err
				}
				if check := settingsShared[key]; check != nil && check.Match(raw) {
					m.settings = setField(m.settings, key, raw)
				}
				return nil
			})
		case "images":
			return s.array(func() error {
				var id string
				if err := word(&id); err != nil {
					return err
				}
				if len(m.images) == maxWants {
					return errTooLong
				}
				m.images = append(m.images, id)
				return nil
			})
		}
		return s.value(nowhere{})
	})
	if err != nil {
		return nil, err
	}
	if x != nil && y != nil && math.Abs(*x) <= farthest && math.Abs(*y) <= farthest {
		at.X, at.Y = *x, *y
		m.at = &at
		if width != nil && height != nil && *width > 0 && *height > 0 && *width <= farthest && *height <= farthest {
			m.view = &view{*x, *y, *width, *height}
		}
	}
	return m, s.end()
}

// settingsShared are the settings of a drawing that belong to it and not to whoever looks at it: those Excalidraw
// writes to its file, each with the values taken from a browser (as JSON).
var settingsShared = map[string]*regexp.Regexp{
	"viewBackgroundColor": regexp.MustCompile(`^"[#a-zA-Z0-9(),.% ]{0,64}"$`),
	"gridSize":            regexp.MustCompile(`^(null|[1-9][0-9]{0,3})$`),
	"gridStep":            regexp.MustCompile(`^[1-9][0-9]{0,3}$`),
	"gridModeEnabled":     regexp.MustCompile(`^(true|false)$`),
}

// outgoing is a message on its way to a browser.
type outgoing struct {
	binary bool
	write  func(io.Writer) error
	// last is set for the one after which the connection is ended.
	last Reason
}

// small is a message made whole at once.
func small(v any) *outgoing {
	return &outgoing{write: func(w io.Writer) error {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		_, err = w.Write(b)
		return err
	}}
}

// writers are used again: with many people one is needed all the time.
var writers = sync.Pool{New: func() any { return bufio.NewWriterSize(nil, 16<<10) }}

// writeElements writes the end of a message: elements and settings, after the fields in front (an object left open).
// It is written piece by piece: a drawing is not put together in memory for everyone who opens it.
func writeElements(front any, elements []*element, settings []field) *outgoing {
	return &outgoing{write: func(to io.Writer) error {
		b, err := json.Marshal(front)
		if err != nil {
			return err
		}
		w := writers.Get().(*bufio.Writer)
		w.Reset(to)
		defer func() { w.Reset(nil); writers.Put(w) }()
		_, _ = w.Write(b[:len(b)-1]) // the writer keeps its first error, for Flush
		_, _ = w.WriteString(`,"elements":[`)
		for i, e := range elements {
			if i > 0 {
				_ = w.WriteByte(',')
			}
			_, _ = w.Write(e.raw)
		}
		_, _ = w.WriteString(`],"appState":{`)
		first := true
		for _, f := range settings {
			if settingsShared[f.key] == nil {
				continue
			}
			if !first {
				_ = w.WriteByte(',')
			}
			first = false
			_, _ = w.WriteString(`"` + f.key + `":`)
			_, _ = w.Write(f.raw)
		}
		_, _ = w.WriteString("}}")
		return w.Flush()
	}}
}
