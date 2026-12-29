package termleaf

import (
	"encoding/binary"
	"errors"
	"math/bits"
	"reflect"
	"testing"
)

// testAdaptiveCodec is a tiny test-only AdaptiveCodec supporting CodecAllLive
// and CodecDense payloads (plus compact CodecSparseMasks for inline adaptive
// tests) so termleaf's full adaptive inline and dictionary paths are tested
// without duplicating github.com/thesyncim/vibecodec/termposting.
type testAdaptiveCodec struct{}

type testMaskIter struct {
	masks [TileChunks]uint64
	chunk int
}

func (it *testMaskIter) Next() (Mask, bool) {
	for it.chunk < TileChunks {
		c := it.chunk
		it.chunk++
		if m := it.masks[c]; m != 0 {
			return Mask{Chunk: uint8(c), Bits: m}, true
		}
	}
	return Mask{}, false
}

func (testAdaptiveCodec) DecodeMasks(p Posting, component []byte, live *[TileChunks]uint64, dst *[TileChunks]uint64) error {
	if live == nil || p.Rows == 0 {
		return errors.New("test codec: empty or missing live mask")
	}
	var payload []byte
	switch p.Placement {
	case PlacementInline:
		if int(p.EncodedBytes) > InlineBytes || len(component) != 0 {
			return errors.New("test codec: invalid inline placement")
		}
		payload = p.Inline[:p.EncodedBytes]
	case PlacementManifest:
		if int(p.EncodedBytes) != len(component) || int(p.EncodedBytes) <= InlineBytes || len(component) > MaxPayloadBytes {
			return errors.New("test codec: invalid manifest placement")
		}
		if p.ComponentID != computeComponentID(p.Codec, p.Rows, component) {
			return errors.New("test codec: component id mismatch")
		}
		payload = component
	default:
		return errors.New("test codec: invalid placement")
	}

	var out [TileChunks]uint64
	rows := 0
	switch p.Codec {
	case CodecAllLive:
		if len(payload) != 0 {
			return errors.New("test codec: non-empty all-live payload")
		}
		out = *live
		for c := range out {
			rows += bits.OnesCount64(out[c])
		}
	case CodecDense:
		if len(payload) != DenseBytes {
			return errors.New("test codec: bad dense length")
		}
		for c := range out {
			w := binary.LittleEndian.Uint64(payload[c*8 : c*8+8])
			if w&^live[c] != 0 {
				return errors.New("test codec: dead row set")
			}
			out[c] = w
			rows += bits.OnesCount64(w)
		}
	case CodecSparseMasks:
		if len(payload) < 1 {
			return errors.New("test codec: empty sparse masks")
		}
		count := int(payload[0])
		if len(payload) != 1+count*9 || count == 0 {
			return errors.New("test codec: bad sparse masks length")
		}
		prev := -1
		pos := 1
		for range count {
			ch := int(payload[pos])
			w := binary.LittleEndian.Uint64(payload[pos+1 : pos+9])
			pos += 9
			if ch >= TileChunks || ch <= prev || w == 0 || w&^live[ch] != 0 {
				return errors.New("test codec: invalid sparse mask entry")
			}
			out[ch] = w
			rows += bits.OnesCount64(w)
			prev = ch
		}
	default:
		return errors.New("test codec: unsupported codec")
	}
	if rows != int(p.Rows) {
		return errors.New("test codec: row count mismatch")
	}
	*dst = out
	return nil
}

func (c testAdaptiveCodec) Open(p Posting, component []byte, live *[TileChunks]uint64) (AdaptiveIterator, error) {
	var it testMaskIter
	if err := c.DecodeMasks(p, component, live, &it.masks); err != nil {
		return nil, err
	}
	return &it, nil
}

func buildTestPosting(t testing.TB, tileID uint32, posting, live *[TileChunks]uint64) LeafPosting {
	t.Helper()
	var rows int
	var nonEmpty int
	var singleMask uint64
	singleChunk := -1
	allLive := true
	for c := range TileChunks {
		w := posting[c]
		if w != live[c] {
			allLive = false
		}
		if w != 0 {
			rows += bits.OnesCount64(w)
			nonEmpty++
			singleChunk = c
			singleMask = w
		}
	}
	if rows == 0 {
		t.Fatal("empty posting")
	}

	// Fast Chunk0Only direct path for chunk-0 postings.
	if nonEmpty == 1 && singleChunk == 0 {
		return LeafPosting{
			Posting:    Posting{TileID: tileID, Rows: uint16(rows), Codec: CodecSparseMasks, Placement: PlacementInline},
			Live:       cloneTile(live),
			Chunk0Bits: singleMask,
			Chunk0Only: true,
		}
	}

	var rec Posting
	var comp []byte
	rec.TileID = tileID
	rec.Rows = uint16(rows)
	switch {
	case allLive:
		rec.Codec = CodecAllLive
		rec.Placement = PlacementInline
	case nonEmpty*9+1 <= InlineBytes:
		// Encodes 1..2 sparse masks inline (2*9+1 = 19 <= 24).
		rec.Codec = CodecSparseMasks
		rec.Placement = PlacementInline
		rec.Inline[0] = byte(nonEmpty)
		pos := 1
		for c := range TileChunks {
			if posting[c] == 0 {
				continue
			}
			rec.Inline[pos] = byte(c)
			binary.LittleEndian.PutUint64(rec.Inline[pos+1:pos+9], posting[c])
			pos += 9
		}
		rec.EncodedBytes = uint16(pos)
	default:
		// Store as manifest Dense (512 B) to exercise dictionary deduplication & manifest admission.
		var buf [DenseBytes]byte
		for c := range TileChunks {
			binary.LittleEndian.PutUint64(buf[c*8:c*8+8], posting[c])
		}
		rec.Codec = CodecDense
		rec.Placement = PlacementManifest
		rec.EncodedBytes = DenseBytes
		rec.ComponentID = computeComponentID(CodecDense, rec.Rows, buf[:])
		comp = buf[:]
	}
	return LeafPosting{
		Posting:   rec,
		Component: comp,
		Live:      cloneTile(live),
	}
}

func cloneTile(src *[TileChunks]uint64) *[TileChunks]uint64 {
	cp := new([TileChunks]uint64)
	*cp = *src
	return cp
}

func assertPointerFree(t *testing.T, typ reflect.Type) {
	t.Helper()
	if containsPointer(typ) {
		t.Fatalf("type %v contains a pointer", typ)
	}
}

func containsPointer(typ reflect.Type) bool {
	switch typ.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Map, reflect.Chan, reflect.Func, reflect.Interface, reflect.String, reflect.UnsafePointer:
		return true
	case reflect.Array:
		return containsPointer(typ.Elem())
	case reflect.Struct:
		for i := range typ.NumField() {
			if containsPointer(typ.Field(i).Type) {
				return true
			}
		}
	}
	return false
}

func TestAdaptiveCodecRequired(t *testing.T) {
	var live, mask [TileChunks]uint64
	for i := range live {
		live[i] = ^uint64(0)
	}
	mask[1] = 1
	mask[10] = 2
	mask[20] = 4
	storeID := indexTermLeafTestStoreID()
	rec := mustIndexTermLeafKey(t, "adaptive/missing-codec")
	p := buildTestPosting(t, 1, &mask, &live)
	terms := []Term{{
		Key:      rec,
		Postings: []LeafPosting{p},
	}}

	if _, err := Append(nil, storeID, terms); !errors.Is(err, ErrAdaptiveCodecRequired) {
		t.Fatalf("Append without codec = %v, want ErrAdaptiveCodecRequired", err)
	}

	raw, err := AppendWithCodec(nil, storeID, terms, testAdaptiveCodec{})
	if err != nil {
		t.Fatalf("AppendWithCodec: %v", err)
	}
	lookup := func(tileID uint32) *[TileChunks]uint64 {
		if tileID == 1 {
			return &live
		}
		return nil
	}
	if _, err := Open(raw, storeID, lookup); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Open adaptive leaf without codec = %v, want ErrCorrupt", err)
	}
	view, err := OpenWithCodec(raw, storeID, lookup, testAdaptiveCodec{})
	if err != nil {
		t.Fatalf("OpenWithCodec: %v", err)
	}
	match, ok := view.Lookup(rec.Canonical)
	if !ok || match.Len() != 1 {
		t.Fatalf("Lookup failed: ok=%v len=%d", ok, match.Len())
	}
	assertMatch(t, rec.Canonical, match, map[uint32][TileChunks]uint64{1: mask})
}
