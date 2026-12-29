package exacttrie

import (
	"testing"

	"github.com/thesyncim/vibetin/termleaf"
)

func FuzzExtractAndEncode(f *testing.F) {
	plan, err := Compile([][]string{
		{"/a"},
		{"/a", "/b"},
		{"/meta/region"},
		{"/esc/a~1b"},
		{"/items/0"},
		{"/"},
	})
	if err != nil {
		f.Fatal(err)
	}
	f.Add([]byte(`{"a":1,"b":"x","meta":{"region":"us-east-1"},"esc":{"a/b":true},"items":[0,1],"":null}`))
	f.Add([]byte(`{"a":-1.25e+3,"b":{"nested":[1,2]},"esc":{"a\/b":"\uD83D\uDE80"}}`))
	f.Add([]byte(`["not-an-object",123]`))
	f.Add([]byte(`{"a":`))
	f.Add([]byte(`null`))

	f.Fuzz(func(t *testing.T, raw []byte) {
		var sc TermScratch
		mask, err := plan.ExtractFieldsInto(raw, sc.ExtractScratch())
		if err != nil {
			return
		}
		sc.ResetForPlan(plan, mask)
		for idxID := range plan.IndexCount() {
			term, ok, err := plan.EncodeIndexTermInto(idxID, sc.ExtractScratch(), &sc)
			if err != nil {
				continue
			}
			if ok && !termleaf.ValidKey(term) {
				t.Fatalf("idx %d emitted invalid termleaf key %x for %q", idxID, term, raw)
			}
		}
	})
}
