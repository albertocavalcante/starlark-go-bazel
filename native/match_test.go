package native

import "testing"

func TestMatchName(t *testing.T) {
	for _, tc := range []struct {
		pattern, name string
		want          bool
	}{
		{"*", ".a", true},
		{"*a", ".a", false},
		{".*", ".a", true},
		{"a", "a", true},
		{"a", "ab", false},
		{"a*", "a", true},
		{"*ab", "aab", true},
		{"a*a", "a", false},
		{"a*b*c", "abxbc", true},
		{"a*b*c", "abxb", false},
		{"é*", "éa", true},
		{"[a]", "a", false},
		{"?.txt", "é.txt", true},
		{"?.txt", "ab.txt", false},
	} {
		if got := matchName(tc.pattern, tc.name); got != tc.want {
			t.Errorf("matchName(%q, %q) = %v, want %v", tc.pattern, tc.name, got, tc.want)
		}
	}
}

// Many ** must not make the walk slow.
func TestManyRecursiveWildcards(t *testing.T) {
	p := pattern{segments: nil}
	for range 30 {
		p.segments = append(p.segments, "**", "a")
	}
	at := p.start()
	for range 200 {
		at = p.step(at, "a")
	}
	if !at.matches() {
		t.Error("the path does not match")
	}
}
