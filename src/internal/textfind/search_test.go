package textfind

import "testing"

func TestOffsetsReferToOriginalUnicodeText(t *testing.T) {
	text := "Кириллица K \nКлюч k и K"
	matches := All(text, "k")
	want := []string{"K", "k", "K"}
	if len(matches) != len(want) {
		t.Fatalf("matches=%v", matches)
	}
	for i, m := range matches {
		if got := text[m.Start:m.End]; got != want[i] {
			t.Fatalf("match %d=%q want %q", i, got, want[i])
		}
	}
	if got := All("Поиск поиск ПОИСК", "поиск"); len(got) != 3 {
		t.Fatalf("Cyrillic case search: %v", got)
	}
}

func TestLiteralSearchDoesNotInterpretRegexp(t *testing.T) {
	text := "{{date}} [x] (x) [x]"
	for _, q := range []string{"{{date}}", "[x]", "(x)"} {
		for _, m := range All(text, q) {
			if text[m.Start:m.End] != q {
				t.Fatalf("wrong literal match for %q", q)
			}
		}
	}
	if len(All(text, "[x]")) != 2 || len(All(text, "")) != 0 || len(All(text, "missing")) != 0 {
		t.Fatal("wrong count")
	}
}
