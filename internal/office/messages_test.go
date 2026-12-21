package office

import (
	"strings"
	"testing"
)

const aFile = "http://superit-drive:8081/wopi/files/1-7"

var (
	views    = Sender{Source: aFile}
	edits    = Sender{Source: aFile, Change: true, Rename: func() bool { return true }}
	noRename = Sender{Source: aFile, Change: true, Rename: func() bool { return false }}
)

func TestWhatOutsidersMaySendTheEditor(t *testing.T) {
	const (
		nobody  = 0
		editors = 1
		all     = 2
	)
	for message, who := range map[string]int{
		// As the page sends them.
		"coolclient 0.1 1797897600000 1": all,
		"load url=http%3A%2F%2Fsuperit-drive%3A8081%2Fwopi%2Ffiles%2F1-7 accessibilityState=false lang=en deviceFormFactor=desktop timezone=Europe/Budapest": all,
		"clientvisiblearea x=0 y=0 width=9000 height=7000 splitx=0 splity=0 sequence=4":                                                                      all,
		"tilecombine nviewid=0 part=0 width=256 height=256 tileposx=0,3840 tileposy=0,0 tilewidth=3840 tileheight=3840":                                      all,
		"mouse type=buttondown x=400 y=400 count=1 buttons=1 modifier=0":                                                                                     all,
		"key type=input char=0 key=1024":  all, // down
		"key type=up char=0 key=1031":     all, // page down
		"key type=input char=0 key=5121":  all, // Shift, up
		"key type=input char=0 key=8704":  all, // Ctrl+A
		"key type=input char=0 key=8706":  all, // Ctrl+C
		"key type=input char=0 key=1281":  all, // Escape
		"key type=input char=104 key=0":   editors,
		"key type=input char=0 key=1286":  editors, // Delete
		"key type=input char=0 key=8725":  editors, // Ctrl+V
		"key type=input char=0 key=8728":  editors, // Ctrl+X
		"key type=input char=13 key=1280": editors,
		"uno .uno:Copy":                   all,
		"uno .uno:SelectAll":              all,
		"uno .uno:Bold":                   editors,
		"uno .uno:Save":                   editors,
		"uno .uno:Undo":                   editors,
		"uno .uno:Paste":                  editors,
		`uno .uno:EnterString {"StringName":{"type":"string","value":"https://example.com"}}`: editors,
		"uno .uno:InsertGraphic": editors,
		"uno .uno:ExportToPDF":   editors,
		"commandvalues command=.uno:CellCursor?outputHeight=256&outputWidth=256":          all,
		"commandvalues command=.uno:ViewAnnotations":                                      all,
		"commandvalues command=.uno:SetDocumentProperties":                                editors,
		"textinput id=0 text=hello":                                                       editors,
		"removetextcontext id=0 before=1 after=0":                                         editors,
		"paste mimetype=text/plain;charset=utf-8\nhello":                                  editors,
		"save dontTerminateEdit=1 dontSaveIfUnmodified=0":                                 editors,
		"insertfile name=62694E992F922B31-clip.webm type=multimedia width=640 height=360": editors,
		"insertfile name=62694E992F922B31-ny%C3%A1r%201.png type=graphic":                 editors,
		"insertfile name=1797897600 type=graphic":                                         editors,
		"dialogevent 3 {\"id\":\"ok\", \"cmd\": \"click\"}":                               editors,
		"slidelink list":         all,
		"slidelink break part=2": editors,
		"downloadas name=letter.pdf id=print format=pdf options=":                                                 all,
		"renamefile filename=Mine":                                                                                editors,
		"uno .uno:ExecuteSearch " + searches("0"):                                                                 all,
		"uno .uno:ExecuteSearch " + searches("1"):                                                                 all,
		"uno .uno:ExecuteSearch " + searches("2"):                                                                 editors, // replace
		"uno .uno:ExecuteSearch " + searches("3"):                                                                 editors, // replace all
		`uno .uno:ExportDirectToPDF {"SynchronMode":{"type":"boolean","value":false}}`:                            all,
		`uno .uno:ExportToEPUB {"SynchronMode":{"type":"boolean","value":false}}`:                                 editors,
		`uno .uno:ExportDirectToPDF {"URL":{"type":"string","value":"file:///tmp/x.pdf"}}`:                        editors,
		`uno .uno:ExportDirectToPDF`:                                                                              editors,
		`uno .uno:ChangeTheme {"NewTheme":{"type":"string","value":"Dark"}}`:                                      all,
		`uno .uno:InvertBackground {"NewTheme":{"type":"string","value":"Light"}}`:                                all,
		`uno .uno:ChangeTheme {"NewTheme":{"type":"string","value":"Dark"}} `:                                     editors,
		"uno .uno:ExecuteSearch":                                                                                  editors,
		"uno .uno:ExecuteSearch " + searches("0") + searches("3"):                                                 editors,
		"uno .uno:ExecuteSearch " + twoCommands:                                                                   editors,
		"uno .uno:ExecuteSearch " + strings.Replace(twoCommands, "Search", `\u0053earch`, 1):                      editors,
		"uno .uno:ExecuteSearch " + strings.Replace(searches("3"), "SearchItem.Command", "searchitem.command", 1): editors,

		// What only looks like it.
		"":            nobody,
		"\n":          nobody,
		" load url=x": nobody,
		"LOAD url=x":  nobody,
		"load":        nobody,
		"load  url=http%3A%2F%2Fsuperit-drive%3A8081%2Fwopi%2Ffiles%2F1-7":                                 nobody,
		"load url=http%3A%2F%2Fsuperit-drive%3A8081%2Fwopi%2Ffiles%2F1-8 lang=en":                          nobody,
		"load url=http%3A%2F%2Fsuperit-drive%3A8081%2Fwopi%2Ffiles%2F1-7 url=file%3A%2F%2F%2Fetc%2Fpasswd": nobody,
		"load lang=en url=http%3A%2F%2Fsuperit-drive%3A8081%2Fwopi%2Ffiles%2F1-7":                          nobody,
		"load url=%zz":                 nobody,
		"uno":                          nobody,
		"uno Bold":                     nobody,
		"uno  .uno:Copy":               nobody,
		"uno .UNO:Bold":                nobody,
		"uno macro:///Tools.Misc.Main": nobody,
		"uno vnd.sun.star.script:x$main?language=Python":       nobody,
		"commandvalues command=x":                              nobody,
		"commandvalues .uno:CellCursor":                        nobody,
		"commandvalues command=.uno:Undo&.uno:ViewAnnotations": editors,
		"copy":                             nobody,
		"tiles":                            nobody,
		"slidelink":                        nobody,
		"slidelink replace x":              nobody,
		"insertfile name=1 type=selecturl": nobody,
		"insertfile name=http://example.com/a.png type=graphicurl": nobody,
		"insertfile name=..%2F..%2Fetc%2Fpasswd type=graphic":      nobody,
		"insertfile name=http%3A%2F%2Fexample.com type=graphic":    nobody,
		"insertfile name=.. type=graphic":                          nobody,
		"insertfile name=a%0Ab type=graphic":                       nobody,
		"insertfile name=../../etc/passwd type=graphic":            nobody,
		"insertfile type=graphic name=1":                           nobody,

		// What reaches past the document.
		"uno .uno:Open":            nobody,
		"uno .uno:open":            nobody,
		"uno .uno:RunMacro":        nobody,
		"uno .uno:SaveAs":          nobody,
		"uno .uno:Quit":            nobody,
		"uno .uno:Quit?x:string=y": nobody,
		"uno .uno:CloseDoc":        nobody,
		`uno .uno:InsertGraphic {"FileName":{"type":"string","value":"file:///etc/passwd"}}`:      nobody,
		`uno .uno:insertgraphic?FileName:string=file:///etc/passwd`:                               nobody,
		`uno .uno:CompareDocuments {"URL":{"type":"string","value":"https://example.com/a.odt"}}`: nobody,
		`uno .uno:InsertAVMedia {"URL":{"type":"string","value":"https://example.com/a.mp4"}}`:    nobody,

		// The rest the editor knows.
		"saveas url=http://superit-drive:8081/wopi/files/1-9 format=docx options=": nobody,
		"exportas url=wopi:x format=pdf":                                           nobody,
		"resetaccesstoken token":                                                   nobody,
		"switch_request sensitive":                                                 nobody,
		"versionrestore 3":                                                         nobody,
		"removesession 0a":                                                         nobody,
		"browsersetting action=update":                                             nobody,
		"aichat x":                                                                 nobody,
		"executescript x":                                                          nobody,
		"traceeventrecording start":                                                nobody,
		"loggingleveloverride client trace":                                        nobody,
		"toggletiledumping true":                                                   nobody,
		"routetokensanitycheck":                                                    nobody,
		"attemptlock":                                                              nobody,
		"allowlinkupdate":                                                          nobody,
		"exportslides x":                                                           nobody,
		"remotedocsubscribe x":                                                     nobody,
		"remotedoccommand x":                                                       nobody,
		"remotelinkresolve http://localhost":                                       nobody,
		"proxyreturn":                                                              nobody,
		"reloadconfig":                                                             nobody,
		"jserror x":                                                                nobody,
		"ERROR x":                                                                  nobody,
		"somethingnew x":                                                           nobody,
	} {
		if got := views.Passes([]byte(message), true); got != (who == all) {
			t.Errorf("%q from someone who may only view passes: %t", message, got)
		}
		if got := edits.Passes([]byte(message), true); got != (who >= editors) {
			t.Errorf("%q from someone who may edit passes: %t", message, got)
		}
	}
	if noRename.Passes([]byte("renamefile filename=x"), true) || (Sender{Source: aFile, Change: true}).Passes([]byte("renamefile filename=x"), true) {
		t.Error("a rename passes from someone who may not rename")
	}
	if !noRename.Passes([]byte("textinput id=0 text=x"), true) {
		t.Error("someone who may not rename may not write")
	}
}

func searches(command string) string {
	return `{"SearchItem.SearchString":{"type":"string","value":"the"},"SearchItem.Command":{"type":"long","value":` + command + `}}`
}

const twoCommands = `{"SearchItem.Command":{"type":"long","value":3},"SearchItem.Command":{"type":"long","value":0}}`

// Only the start of a long message is looked at. Someone who may only view sends none.
func TestALongMessage(t *testing.T) {
	long := append([]byte("paste mimetype=image/png\n"), make([]byte, 1000)...)
	if !edits.Passes(long, false) || views.Passes(long, false) {
		t.Error("a long paste passes for whoever views, or not for whoever edits")
	}
	for _, line := range []string{"mouse type=move x=1", "uno .uno:Copy", "clientzoom tilepixelwidth=256"} {
		if views.Passes([]byte(line), false) || views.Passes([]byte(line+"\nmore"), true) {
			t.Errorf("%q with more after it passes for someone who may only view", line)
		}
	}
	// A line whose end is not there cannot be checked.
	for _, line := range []string{"load url=http%3A%2F%2Fsuperit-drive%3A8081%2Fwopi%2Ffiles%2F1-7 lang=en", "renamefile filename=x", "insertfile name=1 type=graphic", "slidelink list"} {
		if edits.Passes([]byte(line), false) || !edits.Passes([]byte(line), true) {
			t.Errorf("%q passes without its end, or not with it", line)
		}
	}
}
