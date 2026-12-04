package emu

// Glob matches s against a Redis glob pattern, byte by byte: * any run, ? any byte, [abc] [a-z] [^abc] classes and
// \ to escape. It keeps one backtrack point, so it runs in O(len(pat)*len(s)) however many stars the pattern has.
func Glob(pat, s string) bool {
	pi, si, star, mark := 0, 0, -1, 0
	for si < len(s) {
		if pi < len(pat) && pat[pi] == '*' {
			for pi < len(pat) && pat[pi] == '*' {
				pi++
			}
			if pi == len(pat) {
				return true
			}
			star, mark = pi, si
			continue
		}
		if pi < len(pat) {
			if next, ok := globItem(pat, pi, s[si]); ok {
				pi, si = next, si+1
				continue
			}
		}
		if star < 0 {
			return false
		}
		mark++
		pi, si = star, mark
	}
	for pi < len(pat) && pat[pi] == '*' {
		pi++
	}
	return pi == len(pat)
}

// globItem matches the single pattern item at pat[pi] against c and returns the index after the item.
func globItem(pat string, pi int, c byte) (int, bool) {
	switch pat[pi] {
	case '?':
		return pi + 1, true
	case '\\':
		if pi+1 < len(pat) {
			return pi + 2, pat[pi+1] == c
		}
	case '[':
		return globClass(pat, pi+1, c)
	}
	return pi + 1, pat[pi] == c
}

// globClass reads a class that starts after its [. An unterminated class runs to the end of the pattern.
func globClass(pat string, i int, c byte) (int, bool) {
	not := i < len(pat) && pat[i] == '^'
	if not {
		i++
	}
	match := false
	for i < len(pat) {
		switch {
		case pat[i] == '\\' && i+1 < len(pat):
			i++
			match = match || pat[i] == c
		case pat[i] == ']':
			return i + 1, match != not
		case i+2 < len(pat) && pat[i+1] == '-':
			lo, hi := pat[i], pat[i+2]
			if lo > hi {
				lo, hi = hi, lo
			}
			match = match || c >= lo && c <= hi
			i += 2
		default:
			match = match || pat[i] == c
		}
		i++
	}
	return len(pat), match != not
}
