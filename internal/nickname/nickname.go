// Package nickname makes up a name for someone who has none to show, such as "Alpine Wanderer". Everyone who has a
// document or a drawing open sees everyone else's name, and nobody's email address or user id may be among them.
package nickname

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"

	"github.com/neonjelly-co/superit-drive/internal/text"
)

// For is the made-up name of who, in lang. The same who always has the same one, and it is the same pair of words in
// every language. who is whatever tells people apart, such as "guest|7": it cannot be read back from the name without
// key, but two people can have the same name, so it is for people to read and never tells the Drive who somebody is.
func For(key []byte, who string, lang text.Lang) string {
	h := hmac.New(sha256.New, key)
	h.Write([]byte("superit-drive nickname\x00" + who))
	sum := h.Sum(nil)
	first := binary.BigEndian.Uint64(sum[:8]) % uint64(len(firsts))
	second := binary.BigEndian.Uint64(sum[8:16]) % uint64(len(seconds))
	return firsts[first].In(lang) + " " + seconds[second].In(lang)
}

// The words go together in any pair, say nothing of who somebody is, and tease nobody.
var firsts = []text.Message{
	text.M("Alpine", "Alpesi"), text.M("Amber", "Borostyán"), text.M("Autumn", "Őszi"), text.M("Azure", "Azúr"),
	text.M("Brave", "Bátor"), text.M("Bright", "Fényes"), text.M("Calm", "Nyugodt"), text.M("Cheerful", "Vidám"),
	text.M("Clever", "Okos"), text.M("Coastal", "Parti"), text.M("Copper", "Réz"), text.M("Coral", "Korall"),
	text.M("Curious", "Kíváncsi"), text.M("Eager", "Lelkes"), text.M("Emerald", "Smaragd"), text.M("Forest", "Erdei"),
	text.M("Friendly", "Barátságos"), text.M("Gentle", "Szelíd"), text.M("Golden", "Arany"), text.M("Highland", "Felföldi"),
	text.M("Indigo", "Indigó"), text.M("Island", "Szigeti"), text.M("Jolly", "Derűs"), text.M("Kind", "Kedves"),
	text.M("Lunar", "Holdfényes"), text.M("Meadow", "Réti"), text.M("Misty", "Ködös"), text.M("Morning", "Hajnali"),
	text.M("Mountain", "Hegyi"), text.M("Nimble", "Fürge"), text.M("Northern", "Északi"), text.M("Ocean", "Óceáni"),
	text.M("Patient", "Türelmes"), text.M("Polar", "Sarki"), text.M("Quiet", "Csendes"), text.M("River", "Folyami"),
	text.M("Silver", "Ezüst"), text.M("Starry", "Csillagos"), text.M("Summer", "Nyári"), text.M("Sunny", "Napos"),
}

var seconds = []text.Message{
	text.M("Badger", "Borz"), text.M("Beaver", "Hód"), text.M("Captain", "Kapitány"), text.M("Comet", "Üstökös"),
	text.M("Crane", "Daru"), text.M("Deer", "Szarvas"), text.M("Dolphin", "Delfin"), text.M("Dragonfly", "Szitakötő"),
	text.M("Explorer", "Felfedező"), text.M("Falcon", "Sólyom"), text.M("Finch", "Pinty"), text.M("Firefly", "Szentjánosbogár"),
	text.M("Fox", "Róka"), text.M("Gardener", "Kertész"), text.M("Hedgehog", "Sün"), text.M("Heron", "Gém"),
	text.M("Kestrel", "Vércse"), text.M("Kingfisher", "Jégmadár"), text.M("Stork", "Gólya"), text.M("Lark", "Pacsirta"),
	text.M("Lynx", "Hiúz"), text.M("Marmot", "Mormota"), text.M("Navigator", "Navigátor"), text.M("Otter", "Vidra"),
	text.M("Owl", "Bagoly"), text.M("Swan", "Hattyú"), text.M("Penguin", "Pingvin"), text.M("Pilot", "Pilóta"),
	text.M("Puffin", "Lunda"), text.M("Rabbit", "Nyúl"), text.M("Raven", "Holló"), text.M("Robin", "Vörösbegy"),
	text.M("Sailor", "Tengerész"), text.M("Seal", "Fóka"), text.M("Sparrow", "Veréb"), text.M("Squirrel", "Mókus"),
	text.M("Swallow", "Fecske"), text.M("Traveller", "Utazó"), text.M("Turtle", "Teknős"), text.M("Wanderer", "Vándor"),
}
