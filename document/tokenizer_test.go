package document

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUnicodeRuneTokenizer(t *testing.T) {
	tokenizer := UnicodeRuneTokenizer{}
	assert.Equal(t, TokenizerIdentity{Name: "unicode-runes", Revision: "v1"}, tokenizer.Identity())
	assert.True(t, tokenizer.PrefixTokenCountsMonotonic())
	got, err := tokenizer.Tokenize("a界🙂", 3)
	require.NoError(t, err)
	assert.Equal(t, []TokenBoundary{{0, 1}, {1, 2}, {2, 3}}, got)
	_, err = tokenizer.Tokenize("a界🙂", 2)
	assert.ErrorIs(t, err, ErrTokenizerLimit)
}
