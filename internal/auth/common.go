package auth

import (
	_ "embed"
	"strings"
	"sync"
	"unicode"
)

//go:embed common_passwords.txt
var commonList string

var commonWords = sync.OnceValue(func() map[string]bool {
	m := map[string]bool{}
	for line := range strings.Lines(commonList) {
		if w := strings.TrimSpace(line); w != "" && !strings.HasPrefix(w, "#") {
			m[w] = true
		}
	}
	return m
})

// sequences are the runs people type along a keyboard or the alphabet.
var sequences = []string{"0123456789", "9876543210", "abcdefghijklmnopqrstuvwxyz", "zyxwvutsrqponmlkjihgfedcba",
	"qwertyuiop", "asdfghjkl", "zxcvbnm", "qazwsxedcrfvtgbyhnujmikolp", "1qaz2wsx3edc4rfv5tgb6yhn7ujm8ik9ol0p", "1q2w3e4r5t6y7u8i9o0p"}

var leet = strings.NewReplacer("@", "a", "4", "a", "0", "o", "1", "i", "!", "i", "3", "e", "$", "s", "5", "s", "7", "t")

// IsCommonPassword reports whether p is a common or guessable password: one on
// the list shipped with the gateway, such a word with digits and symbols
// around it, a short block repeated, a keyboard run, or the account's own
// name. It looks at the whole value and calls nothing outside.
func IsCommonPassword(p, email string) bool {
	words := commonWords()
	s := strings.ToLower(p)
	compact := strings.Map(func(r rune) rune {
		if r == ' ' || r == '-' || r == '_' || r == '.' {
			return -1
		}
		return r
	}, s)
	name, _, _ := strings.Cut(strings.ToLower(email), "@")
	name = strings.NewReplacer(".", "", "-", "", "_", "").Replace(name)
	known := func(w string) bool { return words[w] || (len(name) >= 4 && w == name) }
	trim := func(w string) string {
		return strings.TrimFunc(w, func(r rune) bool { return !unicode.IsLetter(r) })
	}
	for _, w := range []string{s, compact, trim(compact), leet.Replace(trim(compact)), trim(leet.Replace(compact))} {
		if known(w) {
			return true
		}
		// The same block over and over.
		for n := 1; n <= len(w)/2; n++ {
			if len(w)%n == 0 && strings.Repeat(w[:n], len(w)/n) == w && (n <= 4 || known(w[:n])) {
				return true
			}
		}
	}
	// A run, possibly wrapping round.
	for _, q := range sequences {
		if len(compact) > 0 && strings.Contains(strings.Repeat(q, len(compact)/len(q)+2), compact) {
			return true
		}
	}
	return s == strings.ToLower(email)
}
