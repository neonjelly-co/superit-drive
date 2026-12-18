package office

import (
	"encoding/base64"
	"errors"
	"strings"
	"unicode/utf16"
)

// ErrNotUTF7 is a header that is not UTF-7 text.
var ErrNotUTF7 = errors.New("office: not UTF-7")

// DecodeUTF7 reads UTF-7 (RFC 2152), as the editor sends a name it wants a file renamed to (X-WOPI-RequestedName).
// Plain ASCII comes through as it is; "+...-" holds UTF-16 in base64, and "+-" is a plus sign.
func DecodeUTF7(s string) (string, error) {
	var b strings.Builder
	for i := 0; i < len(s); {
		c := s[i]
		if c >= 0x80 {
			return "", ErrNotUTF7
		}
		if c != '+' {
			b.WriteByte(c)
			i++
			continue
		}
		i++
		j := i
		for j < len(s) && isBase64(s[j]) {
			j++
		}
		if j == i {
			if j < len(s) && s[j] == '-' {
				b.WriteByte('+')
				i = j + 1
				continue
			}
			return "", ErrNotUTF7
		}
		raw, err := base64.RawStdEncoding.DecodeString(s[i:j])
		if err != nil || len(raw)%2 != 0 {
			return "", ErrNotUTF7
		}
		units := make([]uint16, len(raw)/2)
		for k := range units {
			units[k] = uint16(raw[2*k])<<8 | uint16(raw[2*k+1])
		}
		b.WriteString(string(utf16.Decode(units)))
		i = j
		if i < len(s) && s[i] == '-' {
			i++
		}
	}
	return b.String(), nil
}

func isBase64(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '+' || c == '/'
}
