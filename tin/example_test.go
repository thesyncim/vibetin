package tin_test

import (
	"bytes"
	"fmt"

	"github.com/thesyncim/vibetin/tin"
)

func ExampleIndex_Score() {
	ix := tin.NewIndex()
	ix.Add(1, "pure Go full-text search engine")
	ix.Add(2, "inverted index with BM25 scoring")
	ix.Add(3, "full-text search with SIMD folding")

	q, err := ix.ParseTINQL(`"full-text search"`)
	if err != nil {
		panic(err)
	}
	hits := ix.Score(q, 5, nil)
	for _, h := range hits {
		fmt.Printf("doc=%d\n", h.Doc)
	}
	// Output:
	// doc=1
	// doc=3
}

func ExampleWriteSealedStream() {
	ix := tin.NewIndex()
	ix.Add(10, "compact block-packed postings")
	ix.Add(20, "hardware CRC32C checksums")

	var buf bytes.Buffer
	if _, err := tin.WriteSealedStream(ix, &buf); err != nil {
		panic(err)
	}
	raw := buf.Bytes()
	sr, err := tin.OpenSealedAt(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		panic(err)
	}
	q, err := sr.ParseTINQL("postings")
	if err != nil {
		panic(err)
	}
	hits, _, err := sr.Score(q, 5, nil, nil)
	if err != nil {
		panic(err)
	}
	fmt.Printf("hits=%d top=%d\n", len(hits), hits[0].Doc)
	// Output:
	// hits=1 top=10
}
