package test

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/neonjelly-co/superit-drive/internal/mail/mailtest"
	"github.com/neonjelly-co/superit-drive/internal/office"
	"github.com/neonjelly-co/superit-drive/test/harness"
)

// Superit Office for guests and visitors, with the real one: what they open goes through the Drive, which passes on only
// what it knows (internal/office/messages.go, internal/server/officeproxy.go). A new version of the editor may need more.
// This finds it out twice: by doing with it what its page does, and by reading its page's program for every message, path
// and query name in it that nobody has looked at.
func TestTheRealOfficeForOutsiders(t *testing.T) {
	smtp := mailtest.Start(t, mailtest.Options{})
	o := harness.StartOffice(t)
	env := mailSettings(smtp)
	maps.Copy(env, o.Env)
	d := harness.StartWith(t, harness.Options{Members: []harness.Member{reka, bence}, Env: env})
	b := d.As(bence)
	place, _ := myFiles(t, d, bence)
	folder := madeFolder(t, b, place, 0, "Clients")
	deep := madeFolder(t, b, place, madeFolder(t, b, place, folder.ID, "Bakery").ID, "2026")
	offer := uploadedInto(t, b, place, deep.ID, "Offer.docx", smallDocument(t))
	_, page := madeLink(t, d, b, place, folder.ID, false)
	invited(t, b, place, folder.ID, anna, "editor", nil)
	guest := withCookie(d, signedIn(t, d, smtp, anna)).From(d.Address)

	var g officeOpened
	harness.EventuallyWithin(t, 30*time.Second, "the Drive has read what the editor opens", func() bool {
		res := guest.Do(t, http.MethodPost, guestItemPath(place, offer.ID, "/office"), nil)
		if res.Status == http.StatusOK {
			res.JSON(t, &g)
		}
		return res.Status == http.StatusOK
	})
	base, src := g.at(t)

	res := atEditor(t, d, http.MethodPost, strings.TrimPrefix(g.EditorURL, "https://"+harness.OfficeGuests), "application/x-www-form-urlencoded",
		strings.NewReader(url.Values{"access_token": {g.AccessToken}, "access_token_ttl": {fmt.Sprint(g.AccessTokenTTL)}}.Encode()))
	if res.Status != http.StatusOK || strings.Contains(string(res.Body), "office.test") {
		t.Fatalf("the editor's page: %d, and it may name the members' address: %.300s", res.Status, res.Body)
	}
	program, languages := "", 0
	t.Run("the page's own files", func(t *testing.T) {
		files := regexp.MustCompile(`(?:src|href)="([^"#]+)"`).FindAllStringSubmatch(string(res.Body), -1)
		if len(files) < 3 {
			t.Fatalf("the page names %d files", len(files))
		}
		for _, m := range files {
			path := strings.TrimPrefix(m[1], "https://"+harness.OfficeGuests)
			if !strings.HasPrefix(path, base+"/browser/") {
				t.Errorf("the page asks for %s, which is not under its ticket", m[1])
				continue
			}
			got := atEditor(t, d, http.MethodGet, path, "", nil)
			// The editor names a style of the integrator's that the image does not have.
			if got.Status != http.StatusOK && !strings.HasSuffix(path, "/branding-desktop.css") {
				t.Errorf("%s: %d", path, got.Status)
			}
			if strings.HasSuffix(path, "/bundle.js") {
				program = string(got.Body)
			}
			if strings.HasSuffix(path, "localizations.json") {
				var lists map[string]any
				if err := json.Unmarshal(got.Body, &lists); err != nil {
					t.Fatalf("%s: %v", path, err)
				}
				words, _ := lists["hu"].(string)
				if !strings.HasPrefix(words, base+"/browser/") || atEditor(t, d, http.MethodGet, words, "", nil).Status != http.StatusOK {
					t.Errorf("%s has its Hungarian words at %q", path, words)
				}
				languages++
			}
		}
		if languages == 0 {
			t.Error("the page names no list of its languages")
		}
	})
	t.Run("the page's program", func(t *testing.T) { nothingNewIn(t, program, src) })

	t.Run("a guest edits, and a visitor looks on", func(t *testing.T) {
		v := visitorOpens(t, d, page, offer.ID)
		editing, looking := openedIn(t, d, g), openedIn(t, d, v)
		if s := looking.Heard(t, "perm: "); s != "perm: readonly" {
			t.Errorf("a visitor's document: %s", s)
		}
		if s := editing.Heard(t, "perm: "); s != "perm: edit" {
			t.Errorf("a guest's document: %s", s)
		}
		stored := func() string {
			document, _ := d.Storage.Get(t, "My files/"+bence.Email+"/Clients/Bakery/2026/Offer.docx")
			return textOf(t, document)
		}
		looking.Send(t, "textinput id=0 text=ByAVisitor")
		editing.Send(t, "textinput id=0 text=ByAGuest")
		editing.Send(t, "save dontTerminateEdit=1 dontSaveIfUnmodified=0")
		harness.EventuallyWithin(t, 30*time.Second, "what the guest wrote is on the storage", func() bool {
			return strings.Contains(stored(), "ByAGuest")
		})
		if text := stored(); strings.Contains(text, "ByAVisitor") {
			t.Errorf("a visitor changed the document: %s", text)
		}

		of := base + "/cool/" + url.QueryEscape(src)
		editing.Send(t, `downloadas name=Offer.pdf id=export format=pdf options={}`)
		id := regexp.MustCompile(`downloadid=(\S+)`).FindStringSubmatch(editing.Heard(t, "downloadas: "))
		if id == nil {
			t.Fatal("the editor names no download")
		}
		if res := atEditor(t, d, http.MethodGet, of+"/download/"+id[1]+"?WOPISrc="+url.QueryEscape(src)+"&compat=/ws", "", nil); res.Status != http.StatusOK || !bytes.HasPrefix(res.Body, []byte("%PDF")) {
			t.Errorf("a PDF of the document: %d %.80q", res.Status, res.Body)
		}

		editing.Send(t, "mouse type=buttondown x=2000 y=2000 count=1 buttons=1 modifier=0")
		editing.Send(t, "mouse type=buttonup x=2000 y=2000 count=1 buttons=1 modifier=0")
		editing.Send(t, "uno .uno:SelectAll")
		editing.Heard(t, "textselection: 1")
		editing.Send(t, "uno .uno:Copy")
		server := regexp.MustCompile(`"Id": *"([^"]+)"`).FindStringSubmatch(editing.Heard(t, "coolserver "))
		view := regexp.MustCompile(`"viewid": *(\d+)`).FindStringSubmatch(editing.Heard(t, "status: "))
		tag := strings.TrimSpace(strings.TrimPrefix(editing.Heard(t, "clipboardkey: "), "clipboardkey: "))
		if server == nil || view == nil {
			t.Fatal("the editor does not say which server and view it is")
		}
		clipboard := base + "/cool/clipboard?WOPISrc=" + url.QueryEscape(src) + "&ServerId=" + server[1] + "&ViewId=" + view[1] + "&Tag=" + tag
		harness.EventuallyWithin(t, 15*time.Second, "what is selected can be copied", func() bool {
			res := atEditor(t, d, http.MethodGet, clipboard+"&MimeType=text/html,text/plain;charset=utf-8", "", nil)
			return res.Status == http.StatusOK && strings.Contains(string(res.Body), "ByAGuest")
		})

		editing.Send(t, "getchildid")
		child := strings.TrimPrefix(strings.TrimSpace(editing.Heard(t, "getchildid: ")), "getchildid: id=")
		form, kind := pictureForm(t, child, g.AccessToken)
		res := atEditor(t, d, http.MethodPost, of+"/insertfile?WOPISrc="+url.QueryEscape(src)+"&compat=/ws", kind, form)
		if res.Status != http.StatusOK {
			t.Errorf("putting a picture in: %d %s", res.Status, res.Body)
		}
		editing.Send(t, "insertfile name="+url.QueryEscape(string(res.Body))+" type=graphic")
		editing.Heard(t, "graphicselection: ")
	})

	t.Run("a guest makes a new document", func(t *testing.T) {
		blank := guest.Get(t, "/s/guest/templates/blank.docx")
		if blank.Status == http.StatusNotFound {
			t.Skip("the interface is not built (make build), and the blank files are part of it")
		}
		res := guest.Do(t, http.MethodPost, guestItemPath(place, folder.ID, "/files?name=Untitled+document.docx&existing=keep-both"), bytes.NewReader(blank.Body))
		if res.Status != http.StatusCreated {
			t.Fatalf("a guest's new document: %d %s", res.Status, res.Body)
		}
		var made itemJSON
		res.JSON(t, &made)
		var opened officeOpened
		if res = guest.Do(t, http.MethodPost, guestItemPath(place, made.ID, "/office"), nil); res.Status != http.StatusOK {
			t.Fatalf("opening it: %d %s", res.Status, res.Body)
		}
		res.JSON(t, &opened)
		s := openedIn(t, d, opened)
		s.Send(t, "textinput id=0 text=WrittenByAGuest")
		s.Send(t, "save dontTerminateEdit=1 dontSaveIfUnmodified=0")
		harness.EventuallyWithin(t, 30*time.Second, "the new document is on the storage", func() bool {
			document, _ := d.Storage.Get(t, "My files/"+bence.Email+"/Clients/Untitled document.docx")
			return strings.Contains(textOf(t, document), "WrittenByAGuest")
		})
		s.Close()
	})

	// The editor takes the renamefile of someone who may not rename for the start of a rename that never ends, and from
	// then on lets nobody open the file or rename it. The Drive leaves it out.
	t.Run("a visitor cannot lock the file up", func(t *testing.T) {
		looking, editing := openedIn(t, d, visitorOpens(t, d, page, offer.ID)), openedIn(t, d, g)
		looking.Send(t, "renamefile filename=ByAVisitor")
		time.Sleep(time.Second)
		openedIn(t, d, visitorOpens(t, d, page, offer.ID))
		editing.Send(t, "renamefile filename=ByAGuest")
		if said := editing.Heard(t, "renamefile: "); !strings.Contains(said, "ByAGuest") {
			t.Errorf("after the guest's rename: %s", said)
		}
	})

	t.Run("closed", func(t *testing.T) {
		for _, path := range []string{"/cool/convert-to", "/cool/convert-to/pdf", "/cool/adminws", "/cool/getMetrics", "/hosting/discovery", "/hosting/capabilities", "/browser/dist/admin/admin.html"} {
			for _, method := range []string{http.MethodGet, http.MethodPost} {
				if res := atEditor(t, d, method, base+path, "", nil); res.Status == http.StatusOK {
					t.Errorf("%s %s: %d", method, path, res.Status)
				}
			}
		}
	})

	t.Run("a removed invitation", func(t *testing.T) {
		s := openedIn(t, d, g)
		for _, line := range accessOf(t, b, itemAccessPath(place, folder.ID)) {
			if line.Guest != nil {
				uninvite(t, b, place, folder.ID, line.Guest.ID)
			}
		}
		harness.Eventually(t, "the guest's connection ends", s.Over)
	})
	for _, secret := range []string{g.AccessToken, strings.TrimPrefix(base, "/s/office/"), strings.TrimPrefix(page, "/s/")} {
		if strings.Contains(d.Logs(), secret) {
			t.Error("the log holds a token, a ticket or a link's address")
		}
	}
}

// looked are the messages in the page's program that the Drive leaves out on purpose, for guests who may edit too, and
// why. What is neither here nor passed on is new: look at what it does (is it about this document only, and this person?),
// and put it on one of the lists.
var looked = map[string]string{
	"aichatapprove:": "the assistant, which is off", "aichatcancel:": "the assistant, which is off",
	"aichat:":               "the assistant, which is off",
	"allowlinkupdate":       "fetches what the document links to",
	"insertfilelist":        "files by their paths, for an editor on one's own computer",
	"routetokensanitycheck": "for several editors behind one address",
	"saveas":                "saves to another address",
	"slideimport":           "slides out of another presentation",
	"start":                 "part of a traceeventrecording", "multipage": "part of an updateviewmode", "true": "part of a reportmousepointer",
	"attemptlock":          "a file somebody else has locked: the Drive has no such locks",
	"executescript":        "runs a script",
	"exportas":             "a dialog that saves to another address",
	"loggingleveloverride": "for whoever runs the editor",
	"proxyreturn":          "from the editor's own proxy",
	"reloadconfig":         "for whoever runs the editor",
	"remotedoccommand":     "another document",
	"remotedocsubscribe":   "another document",
	"remotelinkremove":     "another document",
	"remotelinkresolve":    "another document",
	"removesession":        "another person's session",
	"resetaccesstoken":     "another token in place of the one that was checked",
	"switch_request":       "the editor's settings",
	"toggletiledumping":    "for whoever runs the editor",
	"traceeventrecording":  "for whoever runs the editor",
	"updateviewsettings":   "settings kept with the integrator, which the Drive does not have",
	"versionbar":           "news of a new version of the editor",
	"versionrestore":       "an older version, which the Drive offers itself",
}

// paths are the addresses the page's program makes, as it writes them: passed on, or closed.
var paths = map[string]string{
	"/browser/": "passed on", "/browser/dist": "the page has the version in its place", "/browser/dist/": "the page has the version in its place",
	"/cool": "passed on, as /cool/ws", "/cool/": "the connection's old address, which the page tries when the other fails",
	"/insertfile": "passed on", "/download/": "passed on", "/cool/clipboard": "passed on",
	"/cool/links": "links to other documents, which are off", "/cool/signature": "signing, which is off",
	"/hosting/discovery": "for the integrator",
}

// queries are the query names the page's program writes in capitals: the editor's own.
var queries = []string{"MimeType", "ReconnectToken", "RouteToken", "ServerId", "Tag", "ViewId", "WOPISrc",
	"Columns", "Rows"} // the last two are of a command, not of an address

func nothingNewIn(t *testing.T, program, src string) {
	if len(program) < 1<<20 {
		t.Fatalf("the page's program is %d bytes long", len(program))
	}
	// The program is broken into lines, inside words in quotes too.
	program = strings.ReplaceAll(strings.ReplaceAll(program, "\\\n", ""), "\n", "")
	guest := office.Sender{Source: src, Change: true, Rename: func() bool { return true }}
	words := map[string]bool{}
	for _, arg := range argumentsOf(program, "sendMessage(") {
		for _, said := range spoken.FindAllStringSubmatch(arg, -1) {
			words[said[1]] = true
		}
	}
	if len(words) < 50 {
		t.Errorf("only %d messages were found in the page's program", len(words))
	}
	passed := 0
	for word := range words {
		if passesSomehow(guest, word, src) {
			passed++
			if looked[word] != "" {
				t.Errorf("%q is passed on, and is among those left out", word)
			}
		} else if looked[word] == "" {
			t.Errorf("the page sends %q, which the Drive does not know", word)
		}
	}
	if passed < 40 {
		t.Errorf("only %d of the page's messages are passed on", passed)
	}

	for _, m := range regexp.MustCompile("[\"'`](/(?:cool|hosting|browser|insertfile|download)(?:/[^\"'`?]*)?)").FindAllStringSubmatch(program, -1) {
		if paths[m[1]] == "" {
			t.Errorf("the page has the path %q, which the Drive does not know", m[1])
		}
	}
	for _, made := range []string{"makeHttpUrl(", "makeWsUrl(", "makeHttpUrlWopiSrc(", "makeWsUrlWopiSrc("} {
		for _, arg := range argumentsOf(program, made) {
			for _, m := range regexp.MustCompile("[\"'`](/[a-zA-Z][^\"'`?]*)").FindAllStringSubmatch(arg, -1) {
				if paths[m[1]] == "" {
					t.Errorf("the page makes an address with %q, which the Drive does not know", m[1])
				}
			}
		}
	}
	for _, m := range regexp.MustCompile("[^&][?&]([A-Z][A-Za-z]{2,})=[\"'`]").FindAllStringSubmatch(program, -1) {
		if !slices.Contains(queries, m[1]) {
			t.Errorf("the page has the query name %q, which the Drive does not know", m[1])
		}
	}
}

// spoken is a word at the start of a text in quotes that a message may start with: the first of a call's, or one of two.
var spoken = regexp.MustCompile("(?:^|[(?\\[]|[\"'`)\\]]:) *[\"'`]([a-z][a-z0-9_]+:?)(?:[ \"'`]|\\$)")

// argumentsOf are the arguments of every call of a function in a program.
func argumentsOf(program, call string) []string {
	var out []string
	for rest := program; ; {
		_, after, found := strings.Cut(rest, call)
		if !found {
			return out
		}
		depth, quote, end := 1, byte(0), 0
		for ; end < len(after) && depth > 0; end++ {
			switch c := after[end]; {
			case quote != 0 && c == '\\':
				end++
			case quote != 0:
				if c == quote {
					quote = 0
				}
			case c == '"' || c == '\'' || c == '`':
				quote = c
			case c == '(' || c == '{' || c == '[':
				depth++
			case c == ')' || c == '}' || c == ']':
				depth--
			}
		}
		out = append(out, after[:min(end, len(after))])
		rest = after
	}
}

// passesSomehow says whether any message with this word is passed on.
func passesSomehow(s office.Sender, word, src string) bool {
	return slices.ContainsFunc([]string{"", " x=1", " url=" + url.QueryEscape(src), " .uno:Bold", " command=.uno:StyleApply", " name=1 type=graphic", " list"},
		func(rest string) bool { return s.Passes([]byte(word+rest), true) })
}

// officeOpened is what the Drive answers when a file is opened in the editor.
type officeOpened struct {
	EditorURL      string `json:"editorUrl"`
	AccessToken    string `json:"accessToken"`
	AccessTokenTTL int64  `json:"accessTokenTtl"`
}

// at is where the editor is for this person, with their ticket, and the file's address for the editor.
func (o officeOpened) at(t *testing.T) (base, src string) {
	t.Helper()
	u, err := url.Parse(o.EditorURL)
	if err != nil || u.Host != harness.OfficeGuests {
		t.Fatalf("the editor's address is %q", o.EditorURL)
	}
	base, _, _ = strings.Cut(u.Path, "/browser/")
	return base, u.Query().Get("WOPISrc")
}

// visitorOpens opens a file through a link, and reads the page's form.
func visitorOpens(t *testing.T, d *harness.Drive, page string, item int64) officeOpened {
	t.Helper()
	res := browser(d).Get(t, fmt.Sprintf("%s/items/%d/edit", page, item))
	action := regexp.MustCompile(`action="([^"]+)"`).FindSubmatch(res.Body)
	token := regexp.MustCompile(`name="access_token" value="([^"]+)"`).FindSubmatch(res.Body)
	if res.Status != http.StatusOK || action == nil || token == nil {
		t.Fatalf("a visitor opening the file: %d %s", res.Status, res.Body)
	}
	return officeOpened{EditorURL: strings.ReplaceAll(string(action[1]), "&amp;", "&"), AccessToken: string(token[1])}
}

// openedIn opens the editor's connection as its page does, and waits for the document.
func openedIn(t *testing.T, d *harness.Drive, o officeOpened) *harness.Socket {
	t.Helper()
	base, src := o.at(t)
	s, err := harness.OpenSocket(t, d.URL, harness.OfficeGuests, "https://"+harness.OfficeGuests, base+"/cool/ws?WOPISrc="+url.QueryEscape(src)+
		"&access_token="+url.QueryEscape(o.AccessToken)+"&access_token_ttl="+fmt.Sprint(o.AccessTokenTTL)+"&no_auth_header=&compat=")
	if err != nil {
		t.Fatal(err)
	}
	s.Send(t, fmt.Sprintf("coolclient 0.1 %d 94.5", time.Now().UnixMilli()))
	s.Send(t, "load url="+url.QueryEscape(src)+" accessibilityState=false lang=en deviceFormFactor=desktop darkTheme=false darkBackground=false timezone=Europe/Budapest clientvisiblearea=0;0;19200;12000")
	s.Heard(t, "status: ")
	return s
}

// atEditor asks the Drive for something on the host outsiders reach the editor at.
func atEditor(t *testing.T, d *harness.Drive, method, path, kind string, body io.Reader) harness.Response {
	t.Helper()
	req, err := http.NewRequest(method, d.URL+path, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = harness.OfficeGuests
	if kind != "" {
		req.Header.Set("Content-Type", kind)
	}
	if method == http.MethodPost {
		req.Header.Set("Origin", "https://"+harness.OfficeGuests)
		if strings.HasSuffix(req.URL.Path, "/cool.html") {
			req.Header.Set("Origin", d.Address)
		}
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return harness.Response{Status: res.StatusCode, Header: res.Header, Body: data}
}

// pictureForm is the form the page puts a picture in with.
func pictureForm(t *testing.T, child, token string) (io.Reader, string) {
	t.Helper()
	var form bytes.Buffer
	w := multipart.NewWriter(&form)
	_ = w.WriteField("access_token", token)
	part, err := w.CreateFormFile("file", "dot.png")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(part, "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89"+
		"\x00\x00\x00\rIDATx\x9cc\xf8\xcf\xc0\xf0\x1f\x00\x05\x00\x01\xff\x89\x99=\x1d\x00\x00\x00\x00IEND\xaeB`\x82")
	w.Close()
	return &form, w.FormDataContentType()
}

const wordXML = `xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"`

// smallDocument is a Word document with one line in it.
func smallDocument(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, f := range [][2]string{
		{"[Content_Types].xml", `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/></Types>`},
		{"_rels/.rels", `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/></Relationships>`},
		{"word/document.xml", `<w:document ` + wordXML + `><w:body><w:p><w:r><w:t>Our offer</w:t></w:r></w:p></w:body></w:document>`},
	} {
		w, err := z.Create(f[0])
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(w, f[1])
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// textOf is the text of a Word document.
func textOf(t *testing.T, document []byte) string {
	t.Helper()
	z, err := zip.NewReader(bytes.NewReader(document), int64(len(document)))
	if err != nil {
		return "" // it is being written
	}
	f, err := z.Open("word/document.xml")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	xml, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return regexp.MustCompile(`<[^>]+>`).ReplaceAllString(string(xml), "")
}
