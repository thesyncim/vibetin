package termleaf

import "testing"

func FuzzOpenLeaf(f *testing.F) {
	var storeID [16]byte
	copy(storeID[:], "fuzz-store-id-01")
	var live [TileChunks]uint64
	live[0] = ^uint64(0)
	lookup := func(tileID uint32) *[TileChunks]uint64 {
		if tileID == 0 {
			return &live
		}
		return nil
	}

	key, ok := AppendKey(nil, []KeyComponent{
		{Kind: KindString, Direction: Ascending, JSON: []byte(`"seed"`)},
	})
	if ok {
		rec, ok := OpenKeyRecord(storeID, key)
		if ok {
			if raw, err := Append(nil, storeID, []Term{{
				Key: rec,
				Postings: []LeafPosting{{
					Posting:    Posting{TileID: 0, Rows: 1},
					Live:       &live,
					Chunk0Bits: 1,
					Chunk0Only: true,
				}},
			}}); err == nil {
				f.Add(raw)
			}
		}
	}
	f.Add([]byte("VJTL"))
	f.Add([]byte("VJDS"))
	f.Add([]byte{})

	f.Fuzz(func(t *testing.T, data []byte) {
		view, err := OpenWithCodec(data, storeID, lookup, testAdaptiveCodec{})
		if err != nil {
			return
		}
		it := view.Ordered()
		for range 16 {
			_, _, ok := it.Next()
			if !ok {
				break
			}
		}
	})
}
