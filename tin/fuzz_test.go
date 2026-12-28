package tin

import "testing"

func FuzzParseAndFold(f *testing.F) {
	seeds := []string{
		"",
		"hello world",
		`"exact phrase"~2`,
		"(alpha OR beta) AND NOT gamma",
		"café naïve résumé",
		"foo* bar? baz",
		"a:1 b:2",
		`"unterminated`,
	}
	for _, s := range seeds {
		f.Add(s)
	}
	ix := NewIndex()
	ix.Add(1, "hello world alpha beta cafe naive resume")
	ix.Add(2, "exact phrase matching with gamma and foo bar")
	ix.Seal()

	f.Fuzz(func(t *testing.T, input string) {
		_, _ = FoldTerm(input)
		q, err := ix.ParseTINQL(input)
		if err != nil {
			return
		}
		_ = ix.Match(q, nil)
		_ = ix.Score(q, 5, nil)
	})
}
