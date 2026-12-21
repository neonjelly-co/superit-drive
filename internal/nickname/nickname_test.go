package nickname

import (
	"slices"
	"strconv"
	"testing"

	"github.com/neonjelly-co/superit-drive/internal/text"
)

func TestSomeoneKeepsTheirNameInEveryLanguage(t *testing.T) {
	key := []byte("key")
	en, hu := For(key, "guest|7", text.English), For(key, "guest|7", text.Hungarian)
	if en != For(key, "guest|7", text.English) {
		t.Error("the same person got another name")
	}
	found := false
	for _, a := range firsts {
		for _, b := range seconds {
			if en == a.In(text.English)+" "+b.In(text.English) {
				found = hu == a.In(text.Hungarian)+" "+b.In(text.Hungarian)
			}
		}
	}
	if !found {
		t.Errorf("%q and %q are not the same two words", en, hu)
	}
}

func TestNamesTellPeopleApart(t *testing.T) {
	key, seen := []byte("key"), map[string]int{}
	for i := range 1000 {
		seen[For(key, "guest|"+strconv.Itoa(i), text.English)]++
	}
	// 1,600 names for 1,000 people: about 740 different ones when each is as likely as the next.
	if len(seen) < 650 {
		t.Errorf("1,000 people share %d names", len(seen))
	}
	differ := 0
	for i := range 100 {
		who := "guest|" + strconv.Itoa(i)
		if For(key, who, text.English) != For([]byte("another"), who, text.English) {
			differ++
		}
	}
	if differ < 90 {
		t.Errorf("only %d of 100 names depend on the key", differ)
	}
}

func TestNoWordIsThereTwice(t *testing.T) {
	for _, words := range [][]text.Message{firsts, seconds} {
		for _, lang := range text.Langs {
			var said []string
			for _, w := range words {
				said = append(said, w.In(lang))
			}
			slices.Sort(said)
			if n := len(slices.Compact(slices.Clone(said))); n != len(words) {
				t.Errorf("%s: %d words, %d different", lang.Code(), len(words), n)
			}
		}
	}
}
