package reader

import (
	"strings"
	"unicode"
)

func catalogWords(text string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	}), " ")
}

// Give the languages the reader already follows and English first choice.
// Keep a fallback when a topic only has coverage in a different language.
func catalogPreferences(catalog []Suggestion, followed []Feed) map[string]bool {
	urls := make(map[string]bool, len(followed))
	for _, feed := range followed {
		urls[feed.URL] = true
	}
	langs := map[string]bool{"English": true}
	for _, item := range catalog {
		if urls[item.URL] {
			langs[item.Language] = true
		}
	}
	return langs
}
