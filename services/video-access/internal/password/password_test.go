package password

import (
	"strings"
	"testing"
)

func TestGenerate(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 500; i++ {
		p, err := Generate()
		if err != nil {
			t.Fatal(err)
		}
		if len(p) != Length {
			t.Fatalf("длина %d, ожидается %d", len(p), Length)
		}
		for _, r := range p {
			if !strings.ContainsRune(Alphabet, r) {
				t.Fatalf("символ %q вне алфавита", r)
			}
		}
		if !strings.ContainsAny(p, upper) || !strings.ContainsAny(p, lower) || !strings.ContainsAny(p, digits) {
			t.Fatalf("нет одного из классов символов: %q", p)
		}
		if seen[p] {
			t.Fatalf("повтор пароля %q", p)
		}
		seen[p] = true
	}
}

func TestAlphabetHasNoLookalikes(t *testing.T) {
	if strings.ContainsAny(Alphabet, "0Oo1lI") {
		t.Fatalf("в алфавите есть похожие символы: %q", Alphabet)
	}
}
