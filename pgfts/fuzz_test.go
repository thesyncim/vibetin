package pgfts

import "testing"

func FuzzParseAndEval(f *testing.F) {
	seeds := []struct {
		doc   string
		query string
	}{
		{"a fat cat sat on a mat", "cat & rat"},
		{"quick brown foxes", "fox <-> brown"},
		{"café com leite", "'cafe' | 'leite'"},
		{"", ""},
		{"((invalid", "((unclosed"},
	}
	for _, s := range seeds {
		f.Add(s.doc, s.query)
	}

	var v TSVector
	var q TSQuery
	f.Fuzz(func(t *testing.T, doc, query string) {
		ToTSVectorInto(&v, ConfigEnglish, doc)
		if err := ParseTSQueryInto(&q, query); err == nil {
			_ = Match(&v, &q)
			_ = Rank(&v, &q, [4]float32{0.1, 0.2, 0.4, 1.0}, 0)
			_ = RankCD(&v, &q, [4]float32{0.1, 0.2, 0.4, 1.0}, 0)
		}
		if err := ToTSQueryInto(&q, ConfigEnglish, query); err == nil {
			_ = Match(&v, &q)
		}
		_ = v.String()
	})
}
