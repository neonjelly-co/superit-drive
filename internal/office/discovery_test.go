package office

import (
	"os"
	"strings"
	"testing"
)

func TestDiscoveryFromCollabora(t *testing.T) {
	f, err := os.Open("testdata/discovery.xml")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	d, err := ParseDiscovery(f)
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Has(); len(got) != len(Extensions) {
		t.Fatalf("opens %v, want %v", got, Extensions)
	}
	url, ok := d.EditorURL("DOCX")
	if !ok || !strings.Contains(url, "cool.html?") || strings.Contains(url, "<") {
		t.Fatalf("docx editor %q, ok %v", url, ok)
	}
	if _, ok := d.EditorURL("txt"); ok {
		t.Fatal("plain text was offered, and version 1 does not edit it")
	}
}

func TestDiscoveryDropsPlaceholdersAndPrefersEdit(t *testing.T) {
	const doc = `<?xml version="1.0"?>
<wopi-discovery>
  <net-zone name="external-https">
    <app name="writer">
      <action name="view" ext="docx" urlsrc="https://office.example/cool.html?view=1&amp;"/>
      <action name="edit" ext="docx" urlsrc="https://office.example/cool.html?&lt;ui=UI_LLCC&amp;&gt;"/>
    </app>
  </net-zone>
  <net-zone name="other">
    <app name="writer"><action name="edit" ext="docx" urlsrc="https://other.example/no"/></app>
  </net-zone>
</wopi-discovery>`
	d, err := ParseDiscovery(strings.NewReader(doc))
	if err != nil {
		t.Fatal(err)
	}
	url, ok := d.EditorURL(".docx")
	if !ok || url != "https://office.example/cool.html?" || strings.Contains(url, "<") {
		t.Fatalf("got %q, ok %v", url, ok)
	}
}
