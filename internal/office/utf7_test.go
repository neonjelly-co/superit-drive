package office

import "testing"

func TestDecodeUTF7(t *testing.T) {
	for in, want := range map[string]string{
		"Q3 budget":       "Q3 budget",
		"Q3 +AOk-t":       "Q3 ét",
		"+AMEAyQ-":        "ÁÉ",
		"1 +- 1":          "1 + 1",
		"Sz+AOE-ml+AOE-k": "Számlák",
		"+2D3eAA-":        "😀",
		"":                "",
		"a+AOk":           "aé",
		"Report.docx":     "Report.docx",
		"Űrlap +AXA-":     "",
	} {
		got, err := DecodeUTF7(in)
		if want == "" && in != "" {
			if err == nil {
				t.Errorf("%q: got %q, want an error", in, got)
			}
			continue
		}
		if err != nil || got != want {
			t.Errorf("%q: got %q %v, want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"+", "+!", "+A-", "+AOkA-"} {
		if got, err := DecodeUTF7(bad); err == nil {
			t.Errorf("%q: got %q, want an error", bad, got)
		}
	}
}
