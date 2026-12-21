package server

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/neonjelly-co/superit-drive/internal/access"
	"github.com/neonjelly-co/superit-drive/internal/drive"
	"github.com/neonjelly-co/superit-drive/internal/index"
	"github.com/neonjelly-co/superit-drive/internal/office"
	"github.com/neonjelly-co/superit-drive/internal/seldom"
	"github.com/neonjelly-co/superit-drive/internal/settings"
	"github.com/neonjelly-co/superit-drive/internal/text"
	"github.com/neonjelly-co/superit-drive/internal/transfers"
)

// Superit Office for guests and visitors. Members reach the editor at its own address, behind the project's sign-in.
// Guests and visitors cannot, so the Drive passes on to them the part of it that they may use, at an address on a host of
// its own (DRIVE_OUTSIDE_OFFICE_URL, docs/adr/0003): what runs in the editor's page, with somebody's document in it, is
// then on another site than the Drive, whatever that document does.
//
// That host has these routes and nothing else, and the Drive's own has none of them (byHost). Each address starts with a
// ticket that says which guest or public link it is for (office.Ticket). It is no more than a name: guardOffice decides
// on every request by what that person may do then. What belongs to one file needs more:
//
//   - the editor's page and its connection need the file's token, which officeOpen made for that person;
//   - what the page asks for besides (a download, a picture put in, what was copied, a video) carries no token: the
//     editor's page has no place for one. It needs a connection of that person to that file, open right then.
//
// The path and the query sent to the editor are made here, from what was read and checked, never passed on as they came;
// so are the headers. What is not listed does not get there.

// OfficePrefix is where the editor is, on its own host for outsiders.
const OfficePrefix = PublicPrefix + "office"

// officeRoute is what a route of the editor's for outsiders is about.
type officeRoute int

const (
	officeAsset    officeRoute = iota + 1 // one of the editor's own files, the same for every document
	officePage                            // the editor's page
	officeSocket                          // its connection
	officeDownload                        // a file it made: an export, a print, a slide show
	officeInsert                          // a picture, or the like, put into the document
	officeCopied                          // something large that was copied in the document
	officePasted                          // something large to paste into it
	officeMedia                           // a video or a sound in it
)

// officeRoutes are the routes on that host, all under the ticket. Everything else the editor answers stays closed:
// converting files, its console and figures, its settings, other documents, and whatever a new version adds.
func officeRoutes() []route {
	const at = OfficePrefix + "/{ticket}"
	return []route{
		{pattern: "POST " + at + "/browser/{version}/cool.html", office: officePage},
		{pattern: "GET " + at + "/browser/{version}/{file...}", office: officeAsset},
		{pattern: "GET " + at + "/cool/ws", office: officeSocket},
		{pattern: "GET " + at + "/cool/{src}/download/{id}", office: officeDownload},
		{pattern: "POST " + at + "/cool/{src}/insertfile", office: officeInsert},
		{pattern: "GET " + at + "/cool/clipboard", office: officeCopied},
		{pattern: "POST " + at + "/cool/clipboard", office: officePasted},
		{pattern: "GET " + at + "/cool/media", office: officeMedia},
		{pattern: "GET " + at + "/cool/mediavtt", office: officeMedia},
	}
}

const (
	// officeOutsideMost is the largest file the editor opens for outsiders. A larger one can take more of the editor's
	// memory by itself than all outsiders together may; they download it instead.
	officeOutsideMost = 20 * 1000 * 1000
	// officeFormMost is the longest form the editor's page is opened with: a token and when it ends.
	officeFormMost = 8 << 10
	// officePageMost is the longest page the editor may answer with, which is held whole to put its address right.
	officePageMost = 1 << 20
	// officeInsertMost is the most that is put into a document, or pasted, at once.
	officeInsertMost = 64 << 20
	// officeFilesAtOnce is how many of the editor's own files are sent at once, and officeFilesWaiting how many more may
	// wait for officeFilesWait. A page asks for about ninety, most of them small pictures, so they have a line of their
	// own: in the visitors' (visitorsAtOnce) one opening would fill it.
	officeFilesAtOnce  = 24
	officeFilesWaiting = 512
	officeFilesWait    = 20 * time.Second
	// officeFileStall is how long such a file may move no bytes: less than a transfer, as others wait for its turn.
	officeFileStall = 20 * time.Second
)

// outsideOffice is what passes the editor on: its connections to it, the line for its files, and which files outsiders
// have open now.
type outsideOffice struct {
	turns     *admission
	transport http.RoundTripper
	buffers   *sync.Pool
	silent    *seldom.Line // the editor did not answer
	open      *openFiles
}

func newOutsideOffice() outsideOffice {
	return outsideOffice{
		turns: newAdmission(officeFilesAtOnce, officeFilesWaiting, officeFilesWait),
		transport: &http.Transport{
			DialContext:           transfers.Dial(5 * time.Second),
			MaxIdleConnsPerHost:   8,
			IdleConnTimeout:       30 * time.Second,
			ResponseHeaderTimeout: 2 * time.Minute,
			DisableCompression:    true, // passed on as it comes
		},
		buffers: &sync.Pool{New: func() any { b := make([]byte, 16<<10); return &b }},
		silent:  seldom.Every(seldom.Each),
		open:    &openFiles{files: map[openFile]int{}},
	}
}

// openFiles counts the connections outsiders have open, by person and file.
type openFiles struct {
	mu    sync.Mutex
	files map[openFile]int
}

type openFile struct {
	kind            office.Kind
	id, place, item int64
}

func fileOf(c office.Claims) openFile { return openFile{c.Kind, c.ID, c.PlaceID, c.ItemID} }

func (o *openFiles) add(f openFile, n int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.files[f] += n; o.files[f] <= 0 {
		delete(o.files, f)
	}
}

func (o *openFiles) has(f openFile) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.files[f] > 0
}

// byHost gives each host what is its own: the outsiders' editor its routes, and the Drive everything else. Anything else
// on the editor's host is not there, whatever it says about who sent it; and so is the editor at the Drive's address. A
// request is for the editor's host by its Host header, as the reverse proxy passes it on.
func (s *Server) byHost(drive, outside http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		there := s.office != nil && s.office.Outside != nil && settings.SameHost(r.Host, s.office.Outside.Host)
		under := r.URL.Path == OfficePrefix || strings.HasPrefix(r.URL.Path, OfficePrefix+"/")
		if !there && !under {
			drive.ServeHTTP(w, r)
			return
		}
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer") // the address holds the ticket
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("X-Robots-Tag", "noindex, nofollow")
		h.Set("Cache-Control", "no-store")
		h.Set("Content-Security-Policy", visitorPolicy)
		if !there || !under || !plainPath(r.URL) {
			officeNothing(w)
			return
		}
		outside.ServeHTTP(w, r)
	})
}

func officeNothing(w http.ResponseWriter) { w.WriteHeader(http.StatusNotFound) }

// plainPath says whether the path is written the one way the editor's page writes it: nothing encoded, but in the part
// that is a file's address (after /cool/), which is compared whole later; and no part that is empty or only dots. So there
// is no second way to write a path that is not on the list.
func plainPath(u *url.URL) bool {
	parts := strings.Split(strings.TrimPrefix(u.EscapedPath(), "/"), "/")
	for i, p := range parts {
		if p == "" || strings.Trim(p, ".") == "" {
			return false
		}
		if strings.ContainsAny(p, `%\;`) && !(i == 4 && parts[3] == "cool") {
			return false
		}
	}
	return true
}

// guardOffice is guard for a route of the editor's for outsiders: a change or a connection only from the page it belongs
// to, the person whose ticket it is, as the index and the member list have them now, and, for what belongs to a file, that
// file and what they may do with it now.
func (s *Server) guardOffice(w http.ResponseWriter, r *http.Request, rt route) {
	socket := opensWebSocket(r)
	if socket != (rt.office == officeSocket) || s.office == nil || s.office.Outside == nil || s.office.Inside == nil {
		officeNothing(w)
		return
	}
	// The editor's page is opened by a form on the Drive's page. All the rest is asked for by the editor's own.
	from := originOf(s.office.Outside)
	if rt.office == officePage {
		from = s.origin
	}
	if (socket || (r.Method != http.MethodGet && r.Method != http.MethodHead)) && !fromOrigin(r, from) {
		s.logRefusedChange(r)
		s.officeRefuse(w, r, http.StatusForbidden, refusedOrigin)
		return
	}
	ticket, err := office.CheckTicket(s.ticketKey, r.PathValue("ticket"), time.Now())
	if err != nil {
		s.officeRefuse(w, r, http.StatusNotFound, openAgain)
		return
	}
	a := officeAsked{route: rt.office, ticket: ticket}
	var form url.Values
	if rt.office == officePage {
		if form, err = officeForm(w, r); err != nil {
			s.officeRefuse(w, r, http.StatusBadRequest, unreadable)
			return
		}
	}
	if !a.read(r, form) {
		s.officeRefuse(w, r, http.StatusNotFound, openAgain)
		return
	}
	leave, ok := s.outside.turns.enter(r.Context())
	if !ok {
		if r.Context().Err() == nil {
			w.Header().Set("Retry-After", "5")
			s.officeRefuse(w, r, http.StatusServiceUnavailable, visitorsBusy)
		}
		return
	}
	defer leave()
	if rt.office == officeAsset {
		if err := s.outsiderNow(r.Context(), ticket); err != nil {
			s.officeRefused(w, r, err)
			return
		}
		s.passOffice(w, r, a, nil)
		return
	}
	if !s.officeClaims(&a) {
		s.officeRefuse(w, r, http.StatusNotFound, openAgain)
		return
	}
	c, err := s.officeDecide(r.Context(), a)
	if err != nil {
		s.officeRefused(w, r, err)
		return
	}
	switch rt.office {
	case officePage, officeSocket:
		if c.item.Size > officeOutsideMost {
			s.officeRefuse(w, r, http.StatusConflict, tooLargeHere)
			return
		}
		if socket {
			leave() // it goes on for hours, and is bounded by the register of open sessions
			s.connectOffice(w, r, a, c)
			return
		}
		s.passOffice(w, r, a, strings.NewReader(form.Encode()))
	default:
		leave() // it waits for its transfer slot in the outsiders' own line instead, and is decided again then (again.go)
		release, ok := s.waitTurn(w, r, c)
		if !ok {
			return
		}
		defer release()
		if !s.outside.open.has(fileOf(a.claims)) {
			officeNothing(w)
			return
		}
		if _, err := s.officeDecide(r.Context(), a); err != nil {
			s.officeRefused(w, r, err)
			return
		}
		if r.Method == http.MethodPost {
			if r.ContentLength > officeInsertMost {
				w.Header().Set("Connection", "close") // what they send is not read
				w.WriteHeader(http.StatusRequestEntityTooLarge)
				return
			}
			body, done := receiving(w, r)
			defer done()
			s.passOffice(w, r, a, http.MaxBytesReader(w, io.NopCloser(body), officeInsertMost))
			return
		}
		s.passOffice(w, r, a, nil)
	}
}

// An officeAsked is a request for the editor, as it was read: only what is here goes on to it.
type officeAsked struct {
	route  officeRoute
	ticket office.Claims
	// path is what follows the ticket, and query what goes with it, both written anew. src is the file's address in them,
	// "" for the editor's own files, and token the editor's token, where there is one.
	path, query, src, token string
	// claims are who asks, and for which file (officeClaims).
	claims office.Claims
}

// A param is a query value the editor's page sends: its name, what it may be, and whether it must be there or is left out
// of what goes on.
type param struct {
	name  string
	may   *regexp.Regexp
	must  bool
	leave bool
}

var (
	officeVersion = regexp.MustCompile(`^[0-9a-f]{6,64}$`)
	// officeOwnFile is the editor's own files that its page loads: those the browser asked for in the tests, and the other
	// screens' and languages' of the same kind. (branding-….css is asked for and is not there.)
	officeOwnFile = regexp.MustCompile(`^(?:(?:bundle|global|branding)\.js|(?:bundle|branding)\.css|(?:branding|device)-(?:desktop|mobile|tablet)\.css|` +
		`templates/templates\.js|src/app/TaskWorker\.js|cool-help\.html|legal/[A-Za-z0-9-]+(?:-LICENSE)?\.(?:html|txt)|` +
		`l10n/(?:uno/)?[A-Za-z0-9_@-]+\.json|images/(?:[A-Za-z0-9_-]+/)*[A-Za-z0-9_-][A-Za-z0-9_.-]*\.(?:svg|png|gif|jpg|webp|ico|cur))$`)
	officeWord = regexp.MustCompile(`^[A-Za-z0-9_.-]{0,200}$`)
	anySource  = regexp.MustCompile(`^https?://[^\s]{1,500}$`)
	anyToken   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,500}\.[A-Za-z0-9_-]{1,100}$`)

	theSource = param{name: "WOPISrc", may: anySource, must: true}
	// compat is the end of the path once more, or that of the page's connection, for proxies between the page and the editor
	// that lose it.
	compat = param{name: "compat", may: regexp.MustCompile(`^(?:/ws|/insertfile|/download/[A-Za-z0-9_.-]{1,200})?$`)}
)

func officeParams(route officeRoute) []param {
	word := func(name string) param { return param{name: name, may: officeWord} }
	switch route {
	case officePage:
		return []param{theSource, word("lang"), word("closebutton")}
	case officeSocket:
		return []param{theSource, {name: "access_token", may: anyToken, must: true}, word("access_token_ttl"), word("no_auth_header"), compat,
			{name: "permission", may: regexp.MustCompile(`^(?:edit|view|readonly)$`)},
			// It would have the editor go on with the session that was cut off, and what its person could do then.
			{name: "ReconnectToken", may: officeWord, leave: true}}
	case officeDownload:
		return []param{theSource, compat, word("attachment"), word("StartSlideNumber")}
	case officeInsert:
		return []param{theSource, compat}
	case officeCopied, officePasted, officeMedia:
		return []param{theSource, word("ServerId"), word("ViewId"), word("Tag"), word("MediaKey"),
			{name: "MimeType", may: regexp.MustCompile(`^[A-Za-z0-9/;,=.+*-]{0,300}$`)}}
	}
	return nil
}

// read takes from the request what goes on to the editor, and says whether it is all as the editor's page sends it: a path
// on the list, and query values that are known, sent once, and what they should be.
func (a *officeAsked) read(r *http.Request, form url.Values) bool {
	version, id := r.PathValue("version"), r.PathValue("id")
	src := r.PathValue("src") // the file's address in the path
	switch a.route {
	case officeAsset:
		file := r.PathValue("file")
		a.path = "/browser/" + version + "/" + file
		return officeVersion.MatchString(version) && officeOwnFile.MatchString(file) // whatever query there is, is left out
	case officePage:
		a.path = "/browser/" + version + "/cool.html"
		if !officeVersion.MatchString(version) {
			return false
		}
	case officeSocket:
		a.path = "/cool/ws"
	case officeDownload:
		a.path = "/cool/" + url.QueryEscape(src) + "/download/" + id
		if !officeWord.MatchString(id) {
			return false
		}
	case officeInsert:
		a.path = "/cool/" + url.QueryEscape(src) + "/insertfile"
	case officeCopied, officePasted:
		a.path = "/cool/clipboard"
	case officeMedia:
		a.path = "/cool/media"
		if strings.HasSuffix(r.URL.Path, "/mediavtt") {
			a.path = "/cool/mediavtt"
		}
	}
	values, ok := officeQuery(r.URL.RawQuery, officeParams(a.route))
	if !ok {
		return false
	}
	a.src, a.token, a.query = values.get("WOPISrc"), values.get("access_token"), values.write()
	if a.route == officePage {
		a.token = form.Get("access_token")
	}
	return r.PathValue("src") == "" || src == a.src
}

type officeValues []struct{ name, value string }

func (v officeValues) get(name string) string {
	for _, p := range v {
		if p.name == name {
			return p.value
		}
	}
	return ""
}

func (v officeValues) write() string {
	var b strings.Builder
	for i, p := range v {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(p.name + "=")
		if p.name == compat.name {
			b.WriteString(p.value) // as the page writes it
		} else {
			b.WriteString(url.QueryEscape(p.value))
		}
	}
	return b.String()
}

// officeQuery reads a query that may hold params. Each may be there once, by its plain name: with two of one, the Drive
// could look at the one and the editor at the other.
func officeQuery(raw string, params []param) (officeValues, bool) {
	seen := map[string]bool{}
	var out officeValues
	for raw != "" {
		var one string
		one, raw, _ = strings.Cut(raw, "&")
		name, escaped, _ := strings.Cut(one, "=")
		value, err := url.QueryUnescape(escaped)
		i := slices.IndexFunc(params, func(p param) bool { return p.name == name })
		if err != nil || i < 0 || seen[name] || !params[i].may.MatchString(value) {
			return nil, false
		}
		seen[name] = true
		if !params[i].leave {
			out = append(out, struct{ name, value string }{name, value})
		}
	}
	return out, !slices.ContainsFunc(params, func(p param) bool { return p.must && !seen[p.name] })
}

// officeForm reads the form the Drive's page opens the editor with: the token, and when it ends, once each.
func officeForm(w http.ResponseWriter, r *http.Request) (url.Values, error) {
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(bodyWait))
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, officeFormMost))
	if err != nil {
		w.Header().Set("Connection", "close") // the deadline stays: nothing more is waited for on this connection
		return nil, err
	}
	_ = rc.SetReadDeadline(time.Time{})
	form, err := url.ParseQuery(string(b))
	if err != nil {
		return nil, err
	}
	for name, v := range form {
		if (name != "access_token" && name != "access_token_ttl") || len(v) != 1 {
			return nil, errors.New("not the form of the Drive's page")
		}
	}
	return form, nil
}

// officeClaims finds who asks, and for which file: by the token, whose person must be the ticket's, or else by the file's
// address, of a file that the ticket's person has open now. Either way the address must be that of the file, written as the
// Drive writes it.
func (s *Server) officeClaims(a *officeAsked) bool {
	if a.route == officePage || a.route == officeSocket {
		claims, err := office.Check(s.officeKey, a.token, time.Now())
		if err != nil || claims.Kind != a.ticket.Kind || claims.ID != a.ticket.ID {
			return false
		}
		a.claims = claims
	} else {
		place, item, ok := wopiFileID(a.src[strings.LastIndex(a.src, "/")+1:])
		if !ok {
			return false
		}
		a.claims = office.Claims{Kind: a.ticket.Kind, ID: a.ticket.ID, PlaceID: place, ItemID: item, Expires: a.ticket.Expires}
		if !s.outside.open.has(fileOf(a.claims)) {
			return false
		}
	}
	return a.src == wopiSrc(s.office.WOPI, a.claims.PlaceID, a.claims.ItemID)
}

// officeDecide decides on a request about a file for whoever asks, with everything read now: to read the file, or to change
// it for what puts something into it.
func (s *Server) officeDecide(ctx context.Context, a officeAsked) (call, error) {
	ask := wopiRead
	if a.route == officeInsert || a.route == officePasted {
		ask = wopiSave
	}
	c, err := s.wopiDecide(ctx, a.claims, ask)
	if err != nil {
		return call{}, err
	}
	return c, s.stillSignedIn(ctx, c.guest)
}

// stillSignedIn is errNoLongerMay for a guest who has signed out everywhere: the editor's address does not say in which
// browser it is open. A visitor has nothing to sign out of.
func (s *Server) stillSignedIn(ctx context.Context, guest *index.Guest) error {
	if guest == nil {
		return nil
	}
	in, err := s.drive.SignedIn(ctx, guest.ID)
	if err == nil && !in {
		err = errNoLongerMay
	}
	return err
}

// outsiderNow says whether the guest or the link of a ticket may open anything at all now (errNoLongerMay when not): it is
// all the editor's own files need, which are the same for every document.
func (s *Server) outsiderNow(ctx context.Context, ticket office.Claims) error {
	if !s.officeTakesOutsiders() {
		return errNoLongerMay
	}
	if ticket.Kind == office.Link {
		l, err := s.drive.LinkByID(ctx, ticket.ID)
		if err != nil {
			return err
		}
		p, err := s.drive.Place(ctx, l.Place)
		if err != nil {
			return err
		}
		it, err := s.drive.Item(ctx, p, l.Item)
		if err != nil {
			return err
		}
		where, err := s.accessAt(ctx, p, idsOf(pathTo(it)))
		if err != nil {
			return err
		}
		if !access.Decide(visitorOf(l, s.members.Current()), access.OpenThroughLink, where) {
			return errNoLongerMay
		}
		return nil
	}
	g, err := s.drive.GuestByID(ctx, ticket.ID)
	if err != nil {
		return err
	}
	if _, member := s.members.Current().ByEmail(g.Address); member {
		return errNoLongerMay
	}
	if err := s.stillSignedIn(ctx, &g); err != nil {
		return err
	}
	open, err := s.guestMayOpenAnything(ctx, g)
	if err == nil && !open {
		err = errNoLongerMay
	}
	return err
}

// officeRefused answers a request that was decided against, or that could not be decided.
func (s *Server) officeRefused(w http.ResponseWriter, r *http.Request, err error) {
	if officeGone(err) {
		s.officeRefuse(w, r, http.StatusNotFound, openAgain)
		return
	}
	if errors.Is(err, context.Canceled) && r.Context().Err() != nil {
		return
	}
	s.log.Error("a request failed", "route", r.Pattern, "error", err)
	s.officeRefuse(w, r, http.StatusInternalServerError, wentWrong)
}

// officeGone says whether err is that there is no such file, link or guest any more, or nothing they may do with it.
func officeGone(err error) bool {
	return slices.ContainsFunc([]error{errNoLongerMay, index.ErrNoPlace, index.ErrNoItem, index.ErrNoLink, index.ErrNoGuest, drive.ErrGone, drive.ErrNotAFile},
		func(e error) bool { return errors.Is(err, e) })
}

// officeRefuse says why, in plain text: a person sees it only when the editor's page itself did not open, in its frame on
// the Drive's page.
func (s *Server) officeRefuse(w http.ResponseWriter, r *http.Request, status int, message text.Message) {
	h, l := w.Header(), text.Of(r)
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Content-Language", l.Code())
	h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors "+s.origin)
	w.WriteHeader(status)
	_, _ = io.WriteString(w, message.In(l)+"\n")
}

// The headers that go on: to the editor what it needs to answer, never who asks (cookies, the Drive's own headers, where
// the request came through); and back from it what says what the answer is, never a cookie, or who else may read it.
var (
	officeAsks = []string{"Accept", "Accept-Encoding", "Accept-Language", "Cache-Control", "Content-Type", "If-Modified-Since",
		"If-None-Match", "If-Range", "Range", "User-Agent"}
	officeAnswers = []string{"Accept-Ranges", "Cache-Control", "Content-Disposition", "Content-Encoding", "Content-Language",
		"Content-Length", "Content-Range", "Content-Type", "Etag", "Expires", "Last-Modified", "Vary"}
)

// forOffice is the request the editor gets for a.
func (s *Server) forOffice(r *http.Request, a officeAsked, body io.Reader) (*http.Request, error) {
	u := url.URL{Scheme: s.office.Inside.Scheme, Host: s.office.Inside.Host, RawPath: a.path, RawQuery: a.query}
	var err error
	if u.Path, err = url.PathUnescape(a.path); err != nil {
		return nil, err
	}
	out, err := http.NewRequestWithContext(r.Context(), r.Method, u.String(), body)
	if err != nil {
		return nil, err
	}
	for _, name := range officeAsks {
		if v := r.Header.Values(name); len(v) == 1 {
			out.Header.Set(name, v[0])
		}
	}
	if _, set := out.Header["User-Agent"]; !set {
		out.Header.Set("User-Agent", "")
	}
	// As members' requests have it, and never what the request said: the editor knows itself by that name, and answers
	// more to one that names whoever keeps its files.
	out.Host = s.office.Public.Host
	if r.Method == http.MethodPost || a.route == officeSocket {
		out.Header.Set("Origin", originOf(s.office.Public))
	}
	return out, nil
}

// passOffice sends the request on to the editor and its answer back, each write to be taken within stall.
func (s *Server) passOffice(w http.ResponseWriter, r *http.Request, a officeAsked, body io.Reader) {
	out, err := s.forOffice(r, a, body)
	if err != nil {
		s.officeRefused(w, r, err)
		return
	}
	if r.Method == http.MethodPost && a.route != officePage {
		out.ContentLength = r.ContentLength
	}
	languages := a.route == officeAsset && officeLanguages.MatchString(a.path)
	// Read here: the page and the lists of its languages, for their addresses, and what was copied, which holds it.
	if a.route == officePage || a.route == officeCopied || languages {
		out.Header.Set("Accept-Encoding", "identity")
	}
	if languages {
		out.Header.Del("Range") // read whole, or not at all
	}
	if a.route == officePage {
		out.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	res, err := s.outside.transport.RoundTrip(out)
	if err != nil {
		s.officeSilent(w, r, err)
		return
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || (res.StatusCode >= 300 && res.StatusCode < 400 && res.StatusCode != http.StatusNotModified) {
		s.officeSilent(w, r, errors.New("it answered "+strconv.Itoa(res.StatusCode)))
		return
	}
	var page []byte
	if a.route == officePage && res.StatusCode == http.StatusOK {
		if page, err = io.ReadAll(io.LimitReader(res.Body, officePageMost+1)); err == nil {
			page, err = s.officePageHere(page, r.PathValue("ticket"))
		}
		if err != nil {
			s.officeSilent(w, r, err)
			return
		}
		res.Header.Set("Content-Length", strconv.Itoa(len(page)))
	}
	if languages && res.StatusCode == http.StatusOK {
		res.Header.Del("Content-Length") // not the length it has here
		if r.Method == http.MethodGet {
			if page, err = io.ReadAll(io.LimitReader(res.Body, officePageMost+1)); err == nil && len(page) > officePageMost {
				err = errors.New("the list of its languages is not as the Drive knows it")
			}
			if err != nil {
				s.officeSilent(w, r, err)
				return
			}
			page = officeUnder(page, r.PathValue("ticket"))
		}
	}
	h := w.Header()
	for _, name := range officeAnswers {
		if v := res.Header.Values(name); len(v) > 0 {
			h[name] = v
		}
	}
	if a.route != officeAsset || res.StatusCode >= 400 {
		h.Set("Cache-Control", "no-store")
	}
	s.officePolicyOf(h, a, res)
	w.WriteHeader(res.StatusCode)
	within := stall
	if a.route == officeAsset || a.route == officePage {
		within = officeFileStall
	}
	to, done := sendingWithin(w, within)
	defer done()
	if page != nil {
		_, _ = to.Write(page)
		return
	}
	buf := s.outside.buffers.Get().(*[]byte)
	defer s.outside.buffers.Put(buf)
	_, _ = io.CopyBuffer(to, res.Body, *buf)
}

// officePolicyOf puts the one policy the answer has in h: the editor's own, with its addresses put right, where it sends
// one. Two would both hold, and the editor's page works under none but its own. Without one, what the editor made of a
// document (a page or a drawing that the browser may show by itself) may load and run nothing. A script has none: it runs
// under the page's that loads it, except a worker, whose own would keep it from working.
func (s *Server) officePolicyOf(h http.Header, a officeAsked, res *http.Response) {
	kind, _, _ := strings.Cut(res.Header.Get("Content-Type"), ";")
	kind = strings.ToLower(strings.TrimSpace(kind))
	const nothing = "default-src 'none'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'none'"
	switch own := res.Header.Get("Content-Security-Policy"); {
	case own != "":
		h.Set("Content-Security-Policy", officeFraming.ReplaceAllLiteralString(s.officeAddresses(own), "frame-ancestors "+s.origin))
	case a.route != officeAsset && (strings.Contains(kind, "html") || strings.Contains(kind, "xml")):
		h.Set("Content-Security-Policy", nothing+"; sandbox")
	case a.route == officeAsset && !strings.Contains(kind, "javascript"):
		h.Set("Content-Security-Policy", nothing)
	default:
		h.Del("Content-Security-Policy")
	}
}

var (
	officeFraming     = regexp.MustCompile(`frame-ancestors[^;]*`)
	officeServiceRoot = regexp.MustCompile(`(data-service-root\s*=\s*")[^"]*"`)
	officeOwnAddress  = regexp.MustCompile(`(["'(])/browser/`)
	// officeLanguages are the lists of where the page finds its words in each language.
	officeLanguages = regexp.MustCompile(`/l10n/(?:[a-z]+-)?localizations\.json$`)
)

// officeAddresses is s with the members' address of the editor, for pages and for connections, replaced by the outsiders'.
func (s *Server) officeAddresses(in string) string {
	from, to := originOf(s.office.Public), originOf(s.office.Outside)
	return strings.NewReplacer(
		strings.Replace(from, "http", "ws", 1), strings.Replace(to, "http", "ws", 1),
		from, to,
		s.office.Public.Host, s.office.Outside.Host,
	).Replace(in)
}

// officeBase is the address of the editor for the person of a ticket.
func (s *Server) officeBase(ticket string) string {
	return originOf(s.office.Outside) + OfficePrefix + "/" + ticket
}

// officePageHere is the editor's page with every address in it under the person's own (officeBase).
func (s *Server) officePageHere(page []byte, ticket string) ([]byte, error) {
	root := []byte(OfficePrefix + "/" + ticket)
	if len(page) > officePageMost || !officeServiceRoot.Match(page) || !officeOwnAddress.Match(page) || bytes.IndexByte(root, '$') >= 0 {
		return nil, errors.New("its page is not as the Drive knows it")
	}
	page = []byte(s.officeAddresses(string(page)))
	page = officeUnder(page, ticket)
	return officeServiceRoot.ReplaceAll(page, []byte("${1}"+string(root)+`"`)), nil
}

// officeUnder is what the editor sent with the addresses of its own files under the ticket. A ticket has no "$" in it.
func officeUnder(in []byte, ticket string) []byte {
	return officeOwnAddress.ReplaceAll(in, []byte("${1}"+OfficePrefix+"/"+ticket+"/browser/"))
}

// officeSilent answers when the editor did not, or not as it should. Anyone with a link can have this logged, so it is
// seldom; the error names no address that holds a token.
func (s *Server) officeSilent(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil {
		return
	}
	s.outside.silent.Log(s.log, slog.LevelWarn, "the office editor did not answer a guest's or a visitor's request as it should",
		"route", r.Pattern, "error", err)
	s.officeRefuse(w, r, http.StatusBadGateway, officeAway)
}
