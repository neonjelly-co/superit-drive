// Package office is how the Drive talks to an online office editor: the discovery document that says which files it
// can open, and the tokens that let that editor read and save one file for one member.
//
// Nothing here answers HTTP. The Drive's own server does that, and asks here what to say.
package office

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Extensions are the kinds of file version 1 opens in the editor, in the order the interface lists them.
var Extensions = []string{"docx", "xlsx", "pptx", "odt", "ods", "odp", "csv"}

// A Discovery is one reading of the editor's discovery document: which address opens each kind of file.
type Discovery struct {
	urls map[string]string
}

// EditorURL is the editor page for a file of this extension (with or without the leading dot), with the discovery
// document's placeholders taken out, so the caller can add WOPISrc, the language and the close button. ok is false
// when this discovery has no editor for it.
func (d *Discovery) EditorURL(ext string) (string, bool) {
	if d == nil {
		return "", false
	}
	ext = strings.TrimPrefix(strings.ToLower(ext), ".")
	raw, ok := d.urls[ext]
	if !ok || raw == "" {
		return "", false
	}
	return cleanURL(raw), true
}

// Has reports which of Extensions this discovery can open, in that order.
func (d *Discovery) Has() []string {
	if d == nil {
		return nil
	}
	var out []string
	for _, ext := range Extensions {
		if _, ok := d.urls[ext]; ok {
			out = append(out, ext)
		}
	}
	return out
}

// placeholder is one of the angle-bracket tokens Collabora leaves in a discovery address, such as "<ui=UI_LLCC&>".
var placeholder = regexp.MustCompile(`<[^>]*>`)

func cleanURL(raw string) string {
	s := placeholder.ReplaceAllString(raw, "")
	return strings.TrimRight(s, "&")
}

type discoveryXML struct {
	Zones []struct {
		Apps []struct {
			Actions []struct {
				Name string `xml:"name,attr"`
				Ext  string `xml:"ext,attr"`
				URL  string `xml:"urlsrc,attr"`
			} `xml:"action"`
		} `xml:"app"`
	} `xml:"net-zone"`
}

// ParseDiscovery reads a discovery document. An edit action wins over a view action for the same extension, and only
// Extensions are kept. The first net-zone is the one the editor means for browsers.
func ParseDiscovery(r io.Reader) (*Discovery, error) {
	var doc discoveryXML
	dec := xml.NewDecoder(io.LimitReader(r, discoveryLimit))
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("the discovery document cannot be read: %w", err)
	}
	urls := map[string]string{}
	view := map[string]string{}
	if len(doc.Zones) > 0 {
		for _, app := range doc.Zones[0].Apps {
			for _, a := range app.Actions {
				ext := strings.ToLower(a.Ext)
				if !known(ext) || a.URL == "" {
					continue
				}
				switch a.Name {
				case "edit":
					urls[ext] = a.URL
				case "view":
					if _, ok := view[ext]; !ok {
						view[ext] = a.URL
					}
				}
			}
		}
	}
	for ext, u := range view {
		if _, ok := urls[ext]; !ok {
			urls[ext] = u
		}
	}
	return &Discovery{urls: urls}, nil
}

func known(ext string) bool {
	for _, e := range Extensions {
		if e == ext {
			return true
		}
	}
	return false
}

// discoveryLimit is the most of a discovery document that is read. The one Collabora publishes is a few dozen kilobytes.
const discoveryLimit = 1 << 20

// refreshEvery is how often a running Drive reads discovery again.
const refreshEvery = 10 * time.Minute

// fetchTimeout is how long one reading of discovery may take.
const fetchTimeout = 5 * time.Second

// A Watcher keeps the latest discovery it could read. A failed reading leaves the previous one in place; with none
// yet, editing is unavailable.
type Watcher struct {
	url    string
	log    *slog.Logger
	client *http.Client
	mu     sync.RWMutex
	cur    *Discovery
}

// Watch reads discovery once and then again every 10 minutes, until ctx ends.
func Watch(ctx context.Context, rawURL string, log *slog.Logger) *Watcher {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	w := &Watcher{url: rawURL, log: log, client: &http.Client{Timeout: fetchTimeout}}
	w.refresh(ctx)
	go w.loop(ctx)
	return w
}

// Current is the latest discovery, or nil when none has been read.
func (w *Watcher) Current() *Discovery {
	if w == nil {
		return nil
	}
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.cur
}

func (w *Watcher) loop(ctx context.Context) {
	tick := time.NewTicker(refreshEvery)
	defer tick.Stop()
	// Until one reading has worked, try again every few seconds: the editor may still be starting.
	retry := time.NewTicker(5 * time.Second)
	defer retry.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			w.refresh(ctx)
		case <-retry.C:
			if w.Current() == nil {
				w.refresh(ctx)
			}
		}
	}
}

func (w *Watcher) refresh(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.url, nil)
	if err != nil {
		w.log.Warn("the office discovery address cannot be read", "error", err)
		return
	}
	res, err := w.client.Do(req)
	if err != nil {
		w.log.Warn("the office editor's discovery could not be read; editing stays as it was", "error", err)
		return
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		w.log.Warn("the office editor's discovery was refused", "status", res.Status)
		return
	}
	d, err := ParseDiscovery(io.LimitReader(res.Body, discoveryLimit))
	if err != nil {
		w.log.Warn("the office editor's discovery could not be read; editing stays as it was", "error", err)
		return
	}
	w.mu.Lock()
	w.cur = d
	w.mu.Unlock()
}
