package termleaf

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math/bits"
	"strings"
	"testing"
)

func TestOpenBuiltAndAdmittedKeyRecord(t *testing.T) {
	storeID := indexTermLeafTestStoreID()
	fx := makeIndexTermLeafFixture(t, 24, 1)
	encoded, err := appendTestLeaf(nil, storeID, fx.terms)
	if err != nil {
		t.Fatal(err)
	}
	view, err := OpenBuiltWithCodec(encoded, storeID, fx.lookup, testAdaptiveCodec{})
	if err != nil {
		t.Fatalf("OpenBuiltWithCodec: %v", err)
	}
	if view.Len() != len(fx.terms) {
		t.Fatalf("Len = %d, want %d", view.Len(), len(fx.terms))
	}
	for i := range fx.terms {
		rec := AdmittedKeyRecord(storeID, fx.terms[i].Key.Canonical)
		if !rec.canonical || rec.RouteHash != fx.terms[i].Key.RouteHash {
			t.Fatalf("AdmittedKeyRecord[%d] mismatch", i)
		}
		m, ok := view.LookupRecord(rec)
		if !ok {
			t.Fatalf("LookupRecord[%d] missed", i)
		}
		assertMatch(t, rec.Canonical, m, fx.expected[string(rec.Canonical)])
	}

	// Dense leaf OpenBuilt path.
	live := [TileChunks]uint64{^uint64(0)}
	denseTerms := make([]Term, 16)
	for i := range denseTerms {
		denseTerms[i] = Term{
			Key: AdmittedKeyRecord(storeID, mustIndexTermLeafKey(t, fmt.Sprintf("dense-%04d", i)).Canonical),
			Postings: []LeafPosting{{
				Posting: Posting{TileID: uint32(i >> 6), Rows: 1},
				Live:    &live, Chunk0Bits: uint64(1) << (i & 63), Chunk0Only: true,
			}},
		}
	}
	denseEnc, err := Append(nil, storeID, denseTerms)
	if err != nil {
		t.Fatal(err)
	}
	denseView, err := OpenBuilt(denseEnc, storeID, func(uint32) *[TileChunks]uint64 { return &live })
	if err != nil {
		t.Fatalf("OpenBuilt(dense): %v", err)
	}
	if denseView.Len() != len(denseTerms) {
		t.Fatalf("dense Len = %d, want %d", denseView.Len(), len(denseTerms))
	}
	// OpenBuilt skips checksum verification on freshly built leaves; Open still rejects.
	corrupt := append([]byte(nil), denseEnc...)
	corrupt[28] ^= 0xff
	if _, err := Open(corrupt, storeID, func(uint32) *[TileChunks]uint64 { return &live }); err == nil {
		t.Fatal("Open accepted corrupt dense checksum")
	}
	if _, err := OpenBuilt(corrupt, storeID, func(uint32) *[TileChunks]uint64 { return &live }); err != nil {
		t.Fatalf("OpenBuilt unexpectedly verified checksum: %v", err)
	}

	// AppendKeyAt bounds check.
	if _, ok := view.AppendKeyAt(-1, nil); ok {
		t.Fatal("AppendKeyAt(-1) succeeded")
	}
	if _, ok := view.AppendKeyAt(view.Len(), nil); ok {
		t.Fatal("AppendKeyAt(Len) succeeded")
	}
	got, ok := view.AppendKeyAt(0, []byte("pre:"))
	if !ok || !bytes.HasPrefix(got, []byte("pre:")) || !bytes.Equal(got[4:], fx.terms[0].Key.Canonical) {
		t.Fatalf("AppendKeyAt(0) = %x, %t", got, ok)
	}
}

func TestKeyArityShortAndLong(t *testing.T) {
	// 1-component non-null (short).
	k1, ok := AppendKey(nil, []KeyComponent{
		{Kind: KindString, Direction: Ascending, JSON: []byte(`"abc"`)},
	})
	if !ok {
		t.Fatal("AppendKey k1 failed")
	}
	if n, hasNull, valid := KeyArity(k1); !valid || n != 1 || hasNull {
		t.Fatalf("KeyArity(k1) = (%d, %v, %v), want (1, false, true)", n, hasNull, valid)
	}

	// 3-component with null (short).
	k2, ok := AppendKey(nil, []KeyComponent{
		{Kind: KindNumber, Direction: Ascending, JSON: []byte(`42`)},
		{Kind: KindNull, Direction: Ascending, JSON: []byte(`null`)},
		{Kind: KindBool, Direction: Ascending, JSON: []byte(`true`)},
	})
	if !ok {
		t.Fatal("AppendKey k2 failed")
	}
	if n, hasNull, valid := KeyArity(k2); !valid || n != 3 || !hasNull {
		t.Fatalf("KeyArity(k2) = (%d, %v, %v), want (3, true, true)", n, hasNull, valid)
	}

	// Long key (> 64 bytes) exercises longKeyArity.
	longJSON := []byte(`"` + strings.Repeat("x", 120) + `"`)
	k3, ok := AppendKey(nil, []KeyComponent{
		{Kind: KindString, Direction: Ascending, JSON: longJSON},
		{Kind: KindNull, Direction: Ascending, JSON: []byte(`null`)},
	})
	if !ok || len(k3) <= 64 {
		t.Fatalf("AppendKey k3 failed or too short: len=%d ok=%v", len(k3), ok)
	}
	if n, hasNull, valid := KeyArity(k3); !valid || n != 2 || !hasNull {
		t.Fatalf("KeyArity(k3) = (%d, %v, %v), want (2, true, true)", n, hasNull, valid)
	}

	// Invalid keys.
	if _, _, valid := KeyArity(nil); valid {
		t.Fatal("accepted empty key")
	}
	if _, _, valid := KeyArity([]byte{0, 0}); valid {
		t.Fatal("accepted 2-byte key")
	}
	if _, _, valid := KeyArity(append(append([]byte(nil), k1...), 0xff)); valid {
		t.Fatal("accepted bad terminator")
	}

	// Zero-alloc short KeyArity.
	if allocs := testing.AllocsPerRun(100, func() {
		n, _, valid := KeyArity(k2)
		if !valid || n != 3 {
			t.Fatal("unexpected")
		}
	}); allocs != 0 {
		t.Fatalf("KeyArity(short) allocs = %.2f, want 0", allocs)
	}
}

func referenceSipHash13(storeID [16]byte, key []byte) uint64 {
	k0 := binary.LittleEndian.Uint64(storeID[0:8])
	k1 := binary.LittleEndian.Uint64(storeID[8:16])
	v0 := k0 ^ 0x736f6d6570736575
	v1 := k1 ^ 0x646f72616e646f6d
	v2 := k0 ^ 0x6c7967656e657261
	v3 := k1 ^ 0x7465646279746573
	round := func() {
		v0 += v1
		v1 = bits.RotateLeft64(v1, 13) ^ v0
		v0 = bits.RotateLeft64(v0, 32)
		v2 += v3
		v3 = bits.RotateLeft64(v3, 16) ^ v2
		v0 += v3
		v3 = bits.RotateLeft64(v3, 21) ^ v0
		v2 += v1
		v1 = bits.RotateLeft64(v1, 17) ^ v2
		v2 = bits.RotateLeft64(v2, 32)
	}
	i := 0
	for ; i+8 <= len(key); i += 8 {
		m := binary.LittleEndian.Uint64(key[i:])
		v3 ^= m
		round()
		v0 ^= m
	}
	b := uint64(len(key)) << 56
	for j := i; j < len(key); j++ {
		b |= uint64(key[j]) << uint(8*(j-i))
	}
	v3 ^= b
	round()
	v0 ^= b
	v2 ^= 0xff
	round()
	round()
	round()
	return v0 ^ v1 ^ v2 ^ v3
}

func TestKeyHashBytesAllTailLengths(t *testing.T) {
	storeID := indexTermLeafTestStoreID()
	for n := 0; n <= 32; n++ {
		buf := make([]byte, n)
		for i := range buf {
			buf[i] = byte(i*37 + 11)
		}
		got := KeyHashBytes(storeID, buf)
		want := referenceSipHash13(storeID, buf)
		if got != want {
			t.Fatalf("len=%d: KeyHashBytes=%#x want=%#x", n, got, want)
		}
	}
}
