package office

import (
	"bytes"
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

// The messages the editor's page sends over its WebSocket, as Superit Office 0.1.1 (Collabora 26.04) has them. A message
// is a line: a word, and what goes with it after spaces; some have a body after the line.
//
// Only what is listed here is passed on for a guest or a visitor. The editor knows many more: some do things to the
// session itself (another token in place of the one that was checked), some to other people's, some have the editor fetch
// an address or open another document, and some are for whoever runs it. One that a new version adds is not passed on
// before somebody has looked at it; the test with the real editor (test/office_test.go) fails when its page sends one.
var (
	// seeing are the words anyone may send: what the page needs to show a file, to move about in it, to select and copy,
	// to search, to run a slide show and to download.
	seeing = words(`coolclient load useractive userinactive ping status
		tile tilecombine tileprocessed canceltiles clientzoom clientvisiblearea
		setclientpart selectclientpart setpage updateviewmode setviewreadonly
		mouse key selecttext resetselection gettextselection rendershapeselection textcursor reportmousepointer
		a11ystate geta11yfocusedparagraph geta11ycaretposition
		commandvalues uno getslide getslidesections getpresentationinfo slideshowfollow slidelink downloadas`)
	// changing are the words of people who may change the file besides.
	changing = words(`textinput removetextcontext paste insertfile getchildid filepickerresult
		save savetostorage closedocument editwithpassword renamefile
		windowkey windowmouse windowgesture windowcommand windowselecttext paintwindow resizewindow
		dialogevent formfieldevent contentcontrolevent completefunction
		moveselectedclientparts selectgraphic selectobjects setobjectpoints setobjectgluepoint setobjecttransform
		setobjectcontrolpoint setobjecthandle insertobjectgluepoint cropobject inplaceobjectarea outlinestate seta11ycaretincell`)

	// viewCommands are the commands (uno) that people who may only view may send, and viewValues what they may ask about
	// the document (commandvalues). Both as the page sends them for a file it may not change.
	viewCommands = words(`Copy SelectAll ExecuteSearch SearchDialog QuickFind Navigator SidebarShow SidebarHide
		MoveKeepInsertMode BottomPaneImpress`)
	viewValues = words(`AcceptTrackedChanges Bookmark Bookmarks CellCursor CharFontName DrawFromTiles Field Fields
		FormulaDepChain Headings LanguageStatus RemoteGrammarCheckers Sections SecurityLabel SentenceCheckingPackages
		SheetGeometryData Signature StyleApply TextFormField TextFormFields TranslationProviders Vector VectorPrimitives
		VectorRenderingFont VectorRenderingGraphics ViewAnnotations ViewAnnotationsPosition ViewRowColumnHeaders`)

	// viewWhole are commands they may send besides, only word for word as the page sends them: the document as a PDF,
	// which the page then downloads, and a dark or a light page, for themselves only. (An EPUB, or a PDF with choices, opens
	// a dialog, which they could not answer.)
	viewWhole = map[string]bool{
		`.uno:ExportDirectToPDF {"SynchronMode":{"type":"boolean","value":false}}`: true,
		`.uno:ChangeTheme {"NewTheme":{"type":"string","value":"Dark"}}`:           true,
		`.uno:ChangeTheme {"NewTheme":{"type":"string","value":"Light"}}`:          true,
		`.uno:InvertBackground {"NewTheme":{"type":"string","value":"Dark"}}`:      true,
		`.uno:InvertBackground {"NewTheme":{"type":"string","value":"Light"}}`:     true,
	}

	// closedCommands are the commands that nobody from outside may send though they may change the file: those that reach
	// past it, or run something. The editor may refuse them itself; that is not relied on. In lower case, as the editor
	// takes a command's name in any.
	closedCommands = words(`open openurl openremote opentemplate newdoc newpresentation autopilotmenu insertdoc saveas saveasremote savetemplate
		saveasurl exportto runmacro macrodialog macroorganizer macrorecorder scriptorganizer basicideappear loadbasic
		quit closewin closedoc closedocs closeframe reload sendmail sendmaildocasms sendmaildocaspdf sendmaildocasooo
		insertexternaldatasource managexmlsource xmlfiltersettings optionstreedialog extensionmanager packagemanager`)
	// fromFile are the commands that take a file by its address when they are told one. The page tells them none: it sends
	// the file itself (insertfile).
	fromFile = words(`insertgraphic insertavmedia insertobject insertobjectfloatingframe insertsound selectbackground
		comparedocuments mergedocuments`)
	// inserted are the kinds of file put in with insertfile, all sent by the page before; the others name an address for
	// the editor to fetch.
	inserted = words(`graphic multimedia selectbackground filepicker comparedocuments`)
)

func words(list string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(list) {
		m[w] = true
	}
	return m
}

// A Sender is who the page's messages come from, for what the Drive passes on to the editor (Passes).
type Sender struct {
	// Source is the address of the file the connection is for (WOPISrc), the only one they may load.
	Source string
	// Change says that they may change the file; without it they may only see it.
	Change bool
	// Rename says whether they may rename it now. It is asked each time: the editor takes the message of someone who may
	// not for the start of a rename, and lets nobody open the file again.
	Rename func() bool
}

var (
	command = regexp.MustCompile(`^\.uno:([A-Za-z0-9_]+)([? ]|$)`)
	// navigation is a key that moves about, without a character: the arrows, Home, End, Page Up and Page Down (1024 to
	// 1031), Escape and Tab, with Shift (4096), Ctrl (8192) or Alt (16384), or none; and Ctrl with A or C.
	navigation   = regexp.MustCompile(`^type=(?:input|up) char=0 key=([0-9]{1,5})(?: |$)`)
	insertedFile = regexp.MustCompile(`^name=(\S+) type=([a-z]+)(?: width=[0-9.]+ height=[0-9.]+)?$`)
	brokenLink   = regexp.MustCompile(`^break (?:part|section)=\S+(?: slides=1)?$`)
)

// Passes says whether a message goes on to the editor. message is the start of it, and whole says that it is all of it.
// What does not pass is left out, and the page hears nothing of it: it is told by the editor itself what it may not do.
func (s Sender) Passes(message []byte, whole bool) bool {
	first, after, ended := bytes.Cut(message, []byte("\n"))
	ended = ended || whole // the line is all there
	if !s.Change && (!whole || len(after) > 0) {
		return false // nothing they may send has more to it than its line
	}
	line := string(first)
	word, rest, _ := strings.Cut(line, " ")
	if !seeing[word] && !(s.Change && changing[word]) {
		return false
	}
	switch word {
	case "load":
		at, _, _ := strings.Cut(rest, " ")
		src, err := url.QueryUnescape(strings.TrimPrefix(at, "url="))
		return ended && strings.HasPrefix(at, "url=") && err == nil && src == s.Source && strings.Count(line, " url=") == 1
	case "renamefile":
		return ended && s.Rename != nil && s.Rename()
	case "slidelink":
		return ended && (rest == "list" || (s.Change && brokenLink.MatchString(rest)))
	case "insertfile":
		m := insertedFile.FindStringSubmatch(rest)
		return ended && m != nil && sentFile(m[1]) && inserted[m[2]]
	case "commandvalues":
		m := command.FindStringSubmatch(strings.TrimPrefix(untilQuery(rest), "command="))
		return strings.HasPrefix(rest, "command=") && m != nil && (s.Change || (ended && viewValues[m[1]]))
	case "uno":
		m := command.FindStringSubmatch(rest)
		if m == nil {
			return false
		}
		if s.Change {
			name := strings.ToLower(m[1])
			return !closedCommands[name] && (!fromFile[name] || strings.TrimSpace(rest) == m[0])
		}
		return ended && (viewWhole[rest] || (viewCommands[m[1]] && (m[1] != "ExecuteSearch" || onlyFinds(rest))))
	case "key":
		return s.Change || (ended && movesAbout(rest))
	}
	return true
}

// sentFile says whether a name is one the editor gave a file that the page sent it, such as 62694E992F922B31-clip.webm: no
// path, and no address.
func sentFile(escaped string) bool {
	name, err := url.QueryUnescape(escaped)
	return err == nil && name != "" && !strings.HasPrefix(name, ".") && !strings.ContainsAny(name, `/\:`) &&
		!strings.ContainsFunc(name, unicode.IsControl)
}

// untilQuery is what a commandvalues message asks for, without the "&…" that may follow its name.
func untilQuery(s string) string {
	name, _, _ := strings.Cut(s, "&")
	return name
}

func movesAbout(key string) bool {
	m := navigation.FindStringSubmatch(key)
	if m == nil {
		return false
	}
	var code int
	for _, d := range m[1] {
		code = code*10 + int(d-'0')
	}
	const shift, ctrl, alt = 4096, 8192, 16384
	if code == 512|ctrl || code == 514|ctrl {
		return true
	}
	code &^= shift | ctrl | alt
	return (code >= 1024 && code <= 1031) || code == 1281 || code == 1282
}

// onlyFinds says whether a search command only looks for something: the same command replaces, too.
func onlyFinds(rest string) bool {
	_, args, _ := strings.Cut(rest, " ")
	var with map[string]struct{ Value any }
	d := json.NewDecoder(strings.NewReader(args))
	if d.Decode(&with) != nil || d.More() {
		return false
	}
	for name := range with {
		// Read by the editor as one name in any case, perhaps; the page has only this one.
		if strings.EqualFold(name, "SearchItem.Command") && name != "SearchItem.Command" {
			return false
		}
	}
	if strings.Count(args, `"SearchItem.Command"`) != 1 || strings.Contains(args, `\u`) {
		return false // none, or two (one written another way), of which the editor may take either
	}
	switch v := with["SearchItem.Command"].Value; v {
	case "0", "1", float64(0), float64(1): // find the next, find them all
		return true
	}
	return false
}
