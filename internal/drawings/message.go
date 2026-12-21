package drawings

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"regexp"
)

// What goes over the connection. A text message is one JSON object with a "type"; a binary message is one image, as
// the JSON object that an .excalidraw file has for it in "files". Either side leaves out what it does not know: a
// message of another type, or more fields in one.
//
// From the Drive:
//
//	{"type": "open", "may": "change" | "view", "name": "Plan.excalidraw", "elements": […], "appState": {…},
//	 "images": ["<id>", …], "limits": {"message": 1048576, "image": 8388608}}
//	      the drawing as it is: once, first of all. images are those the Drive has.
//	{"type": "change", "elements": […], "appState": {…}}
//	      what others changed since: whole elements, to be merged. Any number of changes to one come as its last.
//	{"type": "taken", "n": 7, "refused": [{"id": "…", "why": "full" | "invalid" | "view"}]}
//	      every change up to number 7 was dealt with. A refused element is not in the drawing, and will not be saved.
//	      "view": this person may only watch, and no longer did when it came. Without an id it is the settings.
//	{"type": "image", "why": ""}
//	      the next image sent was taken, or why not: "full", "invalid" or "failed". One for each, in their order.
//	{"type": "save", "state": "saved" | "waiting" | "failed", "why": "full" | "busy" | "storage" | "no-access"}
//	      whether the file holds everything that was taken. After "failed" the Drive goes on trying.
//	{"type": "may", "may": "view"}
//	      from now on this person can only watch.
//	{"type": "closed", "why": …}
//	      the last one, before the Drive ends the connection: one of the Reasons, which it also gives as it closes.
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
//	an image (binary).
//
// Cursors and selections (neonjelly-co/superit#108) are a type of their own, each way, that changes nothing here.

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
	elements []*element
	refused  []refusal
	settings []field
	images   []string
}

const (
	// maxWants is how many images one message asks for.
	maxWants = 10_000
	// maxSetting is the longest value of a setting.
	maxSetting = 100
)

// readMessage reads a text message. An element that may not go into the drawing is in refused; anything that is not
// such a message at all is an error.
func readMessage(b []byte) (*fromBrowser, error) {
	m := &fromBrowser{}
	s := newScanner(bytes.NewReader(b))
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

// writeElements writes the end of a message: elements and settings, after the fields in front (an object left open).
// It is written piece by piece: a drawing is not put together in memory for everyone who opens it.
func writeElements(front any, elements []*element, settings []field) *outgoing {
	return &outgoing{write: func(to io.Writer) error {
		b, err := json.Marshal(front)
		if err != nil {
			return err
		}
		w := bufio.NewWriterSize(to, 16<<10)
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
