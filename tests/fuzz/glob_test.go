package fuzz_test

import (
	"strings"
	"testing"

	"github.com/swiftlylabs/weave/internal/emu"
)

func FuzzGlob(f *testing.F) {
	f.Add("news.*", "news.sports")
	f.Add("user:[0-9]?", "user:7x")
	f.Add(`a\*[^b-d]`, "a*e")
	f.Add("[", "[")
	f.Add(strings.Repeat("*a", 12)+"*b", strings.Repeat("a", 40))
	f.Fuzz(func(t *testing.T, pat, s string) {
		got := emu.Glob(pat, s)
		if !strings.ContainsAny(pat, `*?[\`) && got != (pat == s) {
			t.Fatalf("Glob(%q, %q) = %v for a pattern without special characters", pat, s, got)
		}
		if !emu.Glob("*", s) {
			t.Fatalf(`"*" does not match %q`, s)
		}
		if !strings.ContainsAny(pat, `*?[\`) && strings.Contains(s, pat) && !emu.Glob("*"+pat+"*", s) {
			t.Fatalf("*%s* does not match %q", pat, s)
		}
	})
}
