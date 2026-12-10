package tokens

import (
	"strings"
	"unicode/utf8"
)

// EstimateTokens returns an estimate of the number of tokens in the given text.
func EstimateTokens(text string) int {
	tokenCount := 0

	// FieldsSeq avoids holding every word of a large result in one slice.
	for word := range strings.FieldsSeq(text) {
		// Simple heuristic: longer words typically split into more tokens
		wordLen := utf8.RuneCountInString(word)
		switch {
		case wordLen <= 4:
			tokenCount += 1
		case wordLen <= 8:
			tokenCount += 2
		default:
			// For longer words, assume 1 token per 4 characters, rounded up
			tokenCount += (wordLen + 3) / 4
		}
	}

	return tokenCount
}
