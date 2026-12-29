package termleaf_test

import (
	"fmt"

	"github.com/thesyncim/vibetin/termleaf"
)

func Example() {
	var storeID [16]byte
	copy(storeID[:], "example-store-id")

	var live [termleaf.TileChunks]uint64
	live[0] = ^uint64(0)
	lookup := func(tileID uint32) *[termleaf.TileChunks]uint64 {
		if tileID == 0 {
			return &live
		}
		return nil
	}

	rawA, ok := termleaf.AppendKey(nil, []termleaf.KeyComponent{
		{Kind: termleaf.KindString, Direction: termleaf.Ascending, JSON: []byte(`"alpha"`)},
	})
	if !ok {
		panic("encode alpha")
	}
	rawB, ok := termleaf.AppendKey(nil, []termleaf.KeyComponent{
		{Kind: termleaf.KindString, Direction: termleaf.Ascending, JSON: []byte(`"beta"`)},
	})
	if !ok {
		panic("encode beta")
	}

	recA, _ := termleaf.OpenKeyRecord(storeID, rawA)
	recB, _ := termleaf.OpenKeyRecord(storeID, rawB)

	terms := []termleaf.Term{
		{
			Key: recA,
			Postings: []termleaf.LeafPosting{{
				Posting:    termleaf.Posting{TileID: 0, Rows: 2},
				Live:       &live,
				Chunk0Bits: 0b101,
				Chunk0Only: true,
			}},
		},
		{
			Key: recB,
			Postings: []termleaf.LeafPosting{{
				Posting:    termleaf.Posting{TileID: 0, Rows: 1},
				Live:       &live,
				Chunk0Bits: 0b1000,
				Chunk0Only: true,
			}},
		},
	}

	leafBytes, err := termleaf.Append(nil, storeID, terms)
	if err != nil {
		panic(err)
	}
	view, err := termleaf.Open(leafBytes, storeID, lookup)
	if err != nil {
		panic(err)
	}

	match, found := view.Lookup(rawA)
	fmt.Printf("terms=%d found=%v postings=%d\n", view.Len(), found, match.Len())
	// Output:
	// terms=2 found=true postings=1
}

func ExampleCutLeaves() {
	var storeID [16]byte
	copy(storeID[:], "cut-example-id")

	var live [termleaf.TileChunks]uint64
	live[0] = ^uint64(0)

	var terms []termleaf.Term
	for i := range 32 {
		key, ok := termleaf.AppendKey(nil, []termleaf.KeyComponent{
			{Kind: termleaf.KindNumber, Direction: termleaf.Ascending, JSON: []byte(fmt.Sprintf("%d", i))},
		})
		if !ok {
			panic("encode key")
		}
		rec, _ := termleaf.OpenKeyRecord(storeID, key)
		terms = append(terms, termleaf.Term{
			Key: rec,
			Postings: []termleaf.LeafPosting{{
				Posting:    termleaf.Posting{TileID: 0, Rows: 1},
				Live:       &live,
				Chunk0Bits: 1 << uint(i),
				Chunk0Only: true,
			}},
		})
	}

	totalTerms := 0
	err := termleaf.CutLeaves(terms, termleaf.CutBudget(4096), func(leaf []termleaf.Term, _ bool) error {
		totalTerms += len(leaf)
		return nil
	})
	if err != nil {
		panic(err)
	}
	fmt.Printf("total=%d\n", totalTerms)
	// Output:
	// total=32
}
