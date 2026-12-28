package trgm

import "testing"

func FuzzExtractAndCodec(f *testing.F) {
	seeds := []string{
		"",
		"a",
		"ab",
		"abc",
		"postgresql",
		"São Paulo",
		"%foo_bar%",
	}
	for _, s := range seeds {
		f.Add(s)
	}

	var trgms, encoded, decoded []uint32
	var buf []byte
	f.Fuzz(func(t *testing.T, s string) {
		trgms = ExtractInto(trgms[:0], s)
		encoded = append(encoded[:0], trgms...)
		buf = EncodeTrigramsInto(buf[:0], encoded)
		var err error
		decoded, err = DecodeTrigramsInto(decoded[:0], buf)
		if err != nil {
			t.Fatalf("DecodeTrigramsInto failed on valid encode: %v", err)
		}
		if len(decoded) != len(trgms) {
			t.Fatalf("round-trip len mismatch: got %d, want %d", len(decoded), len(trgms))
		}
		_ = MatchLikePattern(s, "%a%", true, false)
	})
}
