package policy

// matchName reports whether name matches pattern. The only wildcard is '*',
// which matches any run of bytes including '/' and including empty. Everything
// else is literal and case-sensitive. A pattern without '*' is an exact match.
//
// It is the iterative two-pointer algorithm: no recursion, no regexp and no
// allocation, O(len(pattern)*len(name)) in the worst case.
func matchName(pattern, name string) bool {
	p, n := 0, 0
	star, mark := -1, 0 // last '*' in pattern, and the name offset it is trying
	for n < len(name) {
		switch {
		case p < len(pattern) && pattern[p] == '*':
			star, mark = p, n
			p++
		case p < len(pattern) && pattern[p] == name[n]:
			p++
			n++
		case star >= 0:
			// Let the last '*' swallow one more byte and retry.
			mark++
			n = mark
			p = star + 1
		default:
			return false
		}
	}
	for p < len(pattern) && pattern[p] == '*' {
		p++
	}
	return p == len(pattern)
}

// MatchName reports whether name matches pattern with the same glob the allow
// and deny lists use: '*' matches any run of bytes, including '/'. Router
// conditions call it so there is one matcher.
func MatchName(pattern, name string) bool { return matchName(pattern, name) }

// matchAny reports whether name matches any pattern.
func matchAny(patterns []string, name string) bool {
	for _, p := range patterns {
		if matchName(p, name) {
			return true
		}
	}
	return false
}
