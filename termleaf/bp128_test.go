package termleaf

import (
	"bytes"
	"encoding/binary"
	"math/rand"
	"reflect"
	"testing"
)

func TestBP128PackUnpackAllWidths(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	var dst [2048]byte
	var got [300]uint32
	for bw := uint8(0); bw <= 32; bw++ {
		var maxVal uint64
		if bw > 0 {
			maxVal = (uint64(1) << bw) - 1
		}
		for _, n := range []int{0, 1, 2, 7, 8, 15, 16, 17, 31, 32, 63, 64, 127, 128, 129, 257} {
			vals := make([]uint32, n)
			for i := range vals {
				if bw == 0 {
					vals[i] = 0
				} else if bw == 32 {
					vals[i] = rng.Uint32()
				} else {
					vals[i] = uint32(rng.Int63n(int64(maxVal + 1)))
				}
			}
			if n > 0 && bw > 0 {
				vals[n-1] = uint32(maxVal)
			}
			packedLen := bp128PackedBytes(n, bw)
			written := bp128Pack(dst[:packedLen], vals, bw)
			if written != packedLen {
				t.Fatalf("bw=%d n=%d wrote %d, want %d", bw, n, written, packedLen)
			}
			if !bp128ValidatePadding(dst[:packedLen], n, bw) {
				t.Fatalf("bw=%d n=%d failed canonical padding check", bw, n)
			}
			bp128UnpackSlice(dst[:packedLen], got[:n], 0, n, bw)
			for i := range n {
				if got[i] != vals[i] {
					t.Fatalf("bw=%d n=%d full[%d]=%d want %d", bw, n, i, got[i], vals[i])
				}
			}
			for _, start := range []int{0, 1, 3, 7, 16, n / 2} {
				if start >= n {
					continue
				}
				cnt := min(n-start, 19)
				bp128UnpackSlice(dst[:packedLen], got[:cnt], start, cnt, bw)
				for i := range cnt {
					if got[i] != vals[start+i] {
						t.Fatalf("bw=%d n=%d sub[%d+%d]=%d want %d", bw, n, start, i, got[i], vals[start+i])
					}
				}
			}
		}
	}
}

func makeBP128TestFixture(t testing.TB, count int, gapFn func(i int) uint32, mode string) indexTermLeafFixture {
	t.Helper()
	fixture := indexTermLeafFixture{
		terms:    make([]Term, 1),
		live:     make(map[uint32]*[TileChunks]uint64, count),
		expected: make(map[string]map[uint32][TileChunks]uint64, 1),
	}
	key := mustIndexTermLeafKey(t, "bp128/postings/"+mode)
	fixture.terms[0].Key = key
	fixture.terms[0].Postings = make([]LeafPosting, count)
	expected := make(map[uint32][TileChunks]uint64, count)
	tileID := uint32(17)
	for i := range count {
		if i > 0 {
			tileID += 1 + gapFn(i)
		}
		var posting, live [TileChunks]uint64
		switch mode {
		case "direct1_same_row":
			row := 42
			posting[row>>6] = uint64(1) << uint(row&63)
			live[row>>6] = ^uint64(0)
		case "direct1_narrow_rows":
			row := 100 + (i % 16)
			posting[row>>6] = uint64(1) << uint(row&63)
			live[row>>6] = ^uint64(0)
		case "direct1_byte_rows":
			row := (i * 7) % 256
			posting[row>>6] = uint64(1) << uint(row&63)
			live[row>>6] = ^uint64(0)
		case "direct1_wide_rows":
			row := (i * 37) % TileRows
			posting[row>>6] = uint64(1) << uint(row&63)
			live[row>>6] = ^uint64(0)
		case "directn1_same_mask":
			posting[2] = 0x0f0f0f0f
			live[2] = ^uint64(0)
		case "directn1_same_chunk":
			posting[3] = uint64(0x1111)<<uint(i%16) | 0x3
			live[3] = ^uint64(0)
		case "directn1_multi_chunk":
			ch := i % 8
			posting[ch] = uint64(0x55)<<uint(i%16) | 0x11
			live[ch] = ^uint64(0)
		default:
			t.Fatalf("unknown mode %q", mode)
		}
		input := buildTestPosting(t, tileID, &posting, &live)
		fixture.terms[0].Postings[i] = input
		fixture.live[tileID] = input.Live
		expected[tileID] = posting
	}
	fixture.expected[string(key.Canonical)] = expected
	return fixture
}

func TestBP128RoundTripParityAndZeroAllocs(t *testing.T) {
	assertPointerFree(t, reflect.TypeFor[bp128IterCursor]())
	modes := []string{
		"direct1_same_row",
		"direct1_narrow_rows",
		"direct1_byte_rows",
		"direct1_wide_rows",
		"directn1_same_mask",
		"directn1_same_chunk",
		"directn1_multi_chunk",
	}
	for _, mode := range modes {
		t.Run(mode, func(t *testing.T) {
			fixture := makeBP128TestFixture(t, 257, func(i int) uint32 {
				return uint32(1 + (i % 7))
			}, mode)
			encoded, err := appendTestLeaf(nil, indexTermLeafTestStoreID(), fixture.terms)
			if err != nil {
				t.Fatalf("Append: %v", err)
			}
			view, err := openTestLeaf(encoded, indexTermLeafTestStoreID(), fixture.lookup)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			key := fixture.terms[0].Key
			match, ok := view.LookupRecord(key)
			if !ok {
				t.Fatalf("LookupRecord missed")
			}
			assertMatch(t, key.Canonical, match, fixture.expected[string(key.Canonical)])

			block, directOK := view.LookupDirectBlock(key)
			if !directOK || !isIndexTermLeafBP128Block(block.kind) {
				t.Fatalf("expected BP128 block for %s, got ok=%t kind=%d", mode, directOK, block.kind)
			}

			var tileBuf, rowBuf [128]uint32
			seen := 0
			var maskSum uint64
			if !block.ForEachBP128(&tileBuf, &rowBuf, func(tileID uint32, mask Mask) bool {
				wantTile, ok := fixture.expected[string(key.Canonical)][tileID]
				if !ok || wantTile[mask.Chunk] != mask.Bits {
					t.Fatalf("ForEachBP128 mismatch tile=%d ch=%d bits=%x", tileID, mask.Chunk, mask.Bits)
				}
				seen++
				maskSum += mask.Bits
				return true
			}) {
				t.Fatalf("ForEachBP128 returned false")
			}
			if seen != 257 || maskSum == 0 {
				t.Fatalf("ForEachBP128 seen=%d", seen)
			}

			if allocs := testing.AllocsPerRun(100, func() {
				it := block.Iterator()
				cnt := 0
				for {
					_, _, more := it.Next()
					if !more {
						break
					}
					cnt++
				}
				if cnt != 257 {
					t.Fatalf("DirectBlock.Iterator count=%d want 257", cnt)
				}
			}); allocs != 0 {
				t.Fatalf("DirectBlock.Iterator allocs=%.2f want 0", allocs)
			}

			if allocs := testing.AllocsPerRun(100, func() {
				cnt := 0
				block.ForEachBP128(&tileBuf, &rowBuf, func(tileID uint32, mask Mask) bool {
					cnt++
					return true
				})
				if cnt != 257 {
					t.Fatalf("ForEachBP128 count=%d want 257", cnt)
				}
			}); allocs != 0 {
				t.Fatalf("ForEachBP128 allocs=%.2f want 0", allocs)
			}

			if allocs := testing.AllocsPerRun(100, func() {
				it := match.MaskIterator()
				cnt := 0
				for {
					_, _, more := it.Next()
					if !more {
						break
					}
					cnt++
				}
				if cnt != 257 {
					t.Fatalf("MaskIterator count=%d want 257", cnt)
				}
			}); allocs != 0 {
				t.Fatalf("MaskIterator allocs=%.2f want 0", allocs)
			}
			t.Logf("%s: leaf=%d B (%.2f B/posting) kind=%d", mode, len(encoded), float64(len(encoded))/257.0, block.kind)
		})
	}
}

func TestBP128FailClosedCorruption(t *testing.T) {
	fixture := makeBP128TestFixture(t, 64, func(i int) uint32 {
		return uint32(1 + (i % 5))
	}, "direct1_narrow_rows")
	encoded, err := appendTestLeaf(nil, indexTermLeafTestStoreID(), fixture.terms)
	if err != nil {
		t.Fatal(err)
	}
	postingAt := int(binary.LittleEndian.Uint16(encoded[20:22]))
	if encoded[postingAt] != indexTermLeafDirect1BP128 {
		t.Fatalf("expected Direct1BP128, got kind=%d", encoded[postingAt])
	}
	reCRC := func(b []byte) []byte {
		out := append([]byte(nil), b...)
		binary.LittleEndian.PutUint32(out[28:32], indexTermLeafChecksum(out))
		return out
	}
	// 1. Corrupt tileBW to 0 (contiguous forbidden inside BP128).
	bad0 := append([]byte(nil), encoded...)
	bad0[postingAt+2] = 0
	if _, err := openTestLeaf(reCRC(bad0), indexTermLeafTestStoreID(), fixture.lookup); err == nil {
		t.Fatal("accepted tileBW=0 BP128 block")
	}
	// 2. Corrupt rowBW to 13 (> 12).
	bad1 := append([]byte(nil), encoded...)
	bad1[postingAt+3] = 13
	if _, err := openTestLeaf(reCRC(bad1), indexTermLeafTestStoreID(), fixture.lookup); err == nil {
		t.Fatal("accepted rowBW=13 BP128 block")
	}
	// 3. Flip a single payload byte without updating CRC.
	bad2 := append([]byte(nil), encoded...)
	bad2[postingAt+6] ^= 0x01
	if _, err := openTestLeaf(bad2, indexTermLeafTestStoreID(), fixture.lookup); err == nil {
		t.Fatal("accepted CRC-corrupt BP128 leaf")
	}
	// 4. Truncated leaf.
	if _, err := openTestLeaf(encoded[:len(encoded)-1], indexTermLeafTestStoreID(), fixture.lookup); err == nil {
		t.Fatal("accepted truncated BP128 leaf")
	}
}

func TestBP128RejectsNonCanonicalUvarintFallback(t *testing.T) {
	// Hand-craft a valid-CRC VJTL leaf whose non-contiguous Direct1 postings
	// are uvarint-encoded even though BP128 is strictly smaller; Open must reject it.
	storeID := indexTermLeafTestStoreID()
	key := mustIndexTermLeafKey(t, "bp128/non-canonical")
	live := [TileChunks]uint64{^uint64(0)}
	lookup := func(uint32) *[TileChunks]uint64 { return &live }

	const count = 32
	var postingsBuf []byte
	var uvarBuf [binary.MaxVarintLen64]byte
	tile := uint32(10)
	prev := uint32(0)
	for i := range count {
		delta := uint64(tile)
		if i > 0 {
			delta = uint64(tile - prev - 1)
		}
		postingsBuf = append(postingsBuf, indexTermLeafDirect1)
		n := binary.PutUvarint(uvarBuf[:], delta)
		postingsBuf = append(postingsBuf, uvarBuf[:n]...)
		var row [2]byte
		binary.LittleEndian.PutUint16(row[:], uint16(100+(i%4)))
		postingsBuf = append(postingsBuf, row[:]...)
		prev = tile
		tile += uint32(2 + (i % 3))
	}

	const descBytes = indexTermLeafDescriptorBytes
	eqSlots := indexTermLeafEqualitySlots(1)
	eqAt := indexTermLeafHeaderBytes + descBytes
	keyAt := eqAt + eqSlots*2
	postingAt := keyAt + len(key.Canonical)
	dictAt := postingAt + len(postingsBuf)
	raw := make([]byte, dictAt)
	copy(raw[0:4], indexTermLeafMagic[:])
	raw[4] = indexTermLeafVersion
	raw[5] = RestartInterval
	binary.LittleEndian.PutUint32(raw[8:12], uint32(len(raw)))
	binary.LittleEndian.PutUint16(raw[12:14], 1)
	binary.LittleEndian.PutUint16(raw[14:16], count)
	binary.LittleEndian.PutUint16(raw[16:18], indexTermLeafHeaderBytes)
	binary.LittleEndian.PutUint16(raw[18:20], uint16(keyAt))
	binary.LittleEndian.PutUint16(raw[20:22], uint16(postingAt))
	binary.LittleEndian.PutUint16(raw[22:24], uint16(dictAt))
	binary.LittleEndian.PutUint16(raw[24:26], 0)
	binary.LittleEndian.PutUint16(raw[26:28], uint16(dictAt))
	// Term descriptor 0.
	binary.LittleEndian.PutUint16(raw[36:38], uint16(len(key.Canonical)))
	binary.LittleEndian.PutUint16(raw[40:42], uint16(len(key.Canonical)))
	binary.LittleEndian.PutUint16(raw[42:44], count)
	// Equality slot 0 points to term 0.
	slot := int(key.RouteHash) & (eqSlots - 1)
	for i := range eqSlots {
		binary.LittleEndian.PutUint16(raw[eqAt+i*2:], 0xffff)
	}
	binary.LittleEndian.PutUint16(raw[eqAt+slot*2:], 0)
	copy(raw[keyAt:], key.Canonical)
	copy(raw[postingAt:], postingsBuf)
	binary.LittleEndian.PutUint32(raw[28:32], indexTermLeafChecksum(raw))

	if _, err := Open(raw, storeID, lookup); err == nil {
		t.Fatal("accepted non-canonical uvarint posting run where BP128 is smaller")
	}
}

func TestBP128LargePackZeroAllocs(t *testing.T) {
	storeID := indexTermLeafTestStoreID()
	for _, tc := range []struct {
		name string
		mode string
	}{
		{"Direct1", "direct1_narrow_rows"},
		{"DirectN1", "directn1_same_chunk"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := makeBP128TestFixture(t, 512, func(i int) uint32 { return uint32(1 + i%7) }, tc.mode)
			var b Builder
			b.SetAdaptiveCodec(testAdaptiveCodec{})
			encoded, err := b.Append(nil, storeID, fixture.terms)
			if err != nil {
				t.Fatal(err)
			}
			view, err := openTestLeaf(encoded, storeID, fixture.lookup)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := view.LookupDirectBlock(fixture.terms[0].Key); !ok {
				t.Fatal("missing direct block")
			}
			dst := make([]byte, 0, len(encoded)+256)
			allocs := testing.AllocsPerRun(20, func() {
				var err error
				dst, err = b.Append(dst[:0], storeID, fixture.terms)
				if err != nil {
					t.Fatal(err)
				}
			})
			// sync.Pool.Put randomly drops 25% of items under -race.
			if !raceEnabled && allocs != 0 {
				t.Fatalf("%s Append(n=512) allocs = %.2f, want 0", tc.name, allocs)
			}
			if !bytes.Equal(dst, encoded) {
				t.Fatalf("%s non-deterministic BP128 output", tc.name)
			}
		})
	}
}

func FuzzBP128(f *testing.F) {
	f1 := makeBP128TestFixture(f, 32, func(i int) uint32 { return uint32(1 + i%4) }, "direct1_narrow_rows")
	e1, err := appendTestLeaf(nil, indexTermLeafTestStoreID(), f1.terms)
	if err != nil {
		f.Fatal(err)
	}
	f2 := makeBP128TestFixture(f, 32, func(i int) uint32 { return uint32(1 + i%4) }, "directn1_same_chunk")
	e2, err := appendTestLeaf(nil, indexTermLeafTestStoreID(), f2.terms)
	if err != nil {
		f.Fatal(err)
	}
	f.Add(e1)
	f.Add(e2)
	f.Fuzz(func(t *testing.T, data []byte) {
		view, err := openTestLeaf(data, indexTermLeafTestStoreID(), f1.lookup)
		if err != nil {
			_, _ = openTestLeaf(data, indexTermLeafTestStoreID(), f2.lookup)
			return
		}
		it := view.Ordered()
		var prev []byte
		for {
			key, match, ok := it.Next()
			if !ok {
				break
			}
			if !ValidKey(key) || (prev != nil && bytes.Compare(prev, key) >= 0) || match.Len() == 0 {
				t.Fatalf("admitted invalid term %x", key)
			}
			prev = append(prev[:0], key...)
			mit := match.MaskIterator()
			cnt := 0
			for {
				_, _, ok := mit.Next()
				if !ok {
					break
				}
				cnt++
			}
			if cnt == 0 {
				t.Fatalf("empty admitted match")
			}
		}
	})
}

var bp128BenchSink uint64

func BenchmarkBP128NonContiguous(b *testing.B) {
	for _, tc := range []struct {
		name string
		mode string
		gap  func(int) uint32
	}{
		{"Direct1_gap1to8_narrowRow", "direct1_narrow_rows", func(i int) uint32 { return uint32(1 + i%7) }},
		{"Direct1_gap1to8_sameRow", "direct1_same_row", func(i int) uint32 { return uint32(1 + i%7) }},
		{"Direct1_gap1to200_byteRow", "direct1_byte_rows", func(i int) uint32 { return uint32(1 + (i*17)%200) }},
		{"DirectN1_gap1to8_sameMask", "directn1_same_mask", func(i int) uint32 { return uint32(1 + i%7) }},
		{"DirectN1_gap1to8_sameChunk", "directn1_same_chunk", func(i int) uint32 { return uint32(1 + i%7) }},
	} {
		fixture := makeBP128TestFixture(b, 512, tc.gap, tc.mode)
		view := mustopenTestLeafBenchmark(b, fixture)
		key := fixture.terms[0].Key
		block, _ := view.LookupDirectBlock(key)

		b.Run("ForEach/"+tc.name, func(b *testing.B) {
			var tileBuf, rowBuf [128]uint32
			var sink uint64
			b.ReportMetric(float64(view.EncodedBytes()), "leaf-B")
			b.ReportMetric(float64(view.EncodedBytes())/512.0, "B/posting")
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				block.ForEachBP128(&tileBuf, &rowBuf, func(tileID uint32, mask Mask) bool {
					sink += uint64(tileID) + mask.Bits
					return true
				})
			}
			bp128BenchSink = sink
		})

		b.Run("MaskIter/"+tc.name, func(b *testing.B) {
			var sink uint64
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				match, ok := view.LookupRecord(key)
				if !ok {
					b.Fatal("miss")
				}
				it := match.MaskIterator()
				for {
					tile, mask, ok := it.Next()
					if !ok {
						break
					}
					sink += uint64(tile) + mask.Bits
				}
			}
			bp128BenchSink = sink
		})
	}
}
