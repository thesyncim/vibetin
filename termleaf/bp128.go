package termleaf

import (
	"encoding/binary"
	"math/bits"

	"github.com/thesyncim/vibecodec/bp128"
	"github.com/thesyncim/vibemem/memlife"
)

const (
	// indexTermLeafDirect1BP128 encodes a non-contiguous Direct1 posting run:
	// kind(1) | baseTile(uvarint) | tileBW(1) | rowBW(1) | packedTileDeltas |
	// minRow(uint16 LE) | packedRowOffsets.
	indexTermLeafDirect1BP128 = indexTermLeafDirectN1SameMask + 1

	// indexTermLeafDirectN1BP128 encodes a non-contiguous DirectN(count=1)
	// posting run:
	// kind(1) | baseTile(uvarint) | tileBW(1) | flags(1) | packedTileDeltas |
	// [sharedChunk(1) if sameChunk else chunks(count)] |
	// [mask(8) if sameMask else masks(count*8)].
	indexTermLeafDirectN1BP128 = indexTermLeafDirectN1SameMask + 2

	bp128FlagSameChunk = byte(1 << 0)
	bp128FlagSameMask  = byte(1 << 1)
	bp128KnownFlags    = bp128FlagSameChunk | bp128FlagSameMask

	// bp128IterBatch keeps iterator state pointer-free and L1-friendly.
	bp128IterBatch = 16

	bp128MaxPooledCap = 16384
)

type bp128PackScratch struct {
	deltas []uint32
	rows   []uint32
}

var bp128PackScratchPool = memlife.NewPool(nil, (*bp128PackScratch).reset)

func (sc *bp128PackScratch) reset() bool {
	sc.deltas = memlife.ReuseCap(sc.deltas, bp128MaxPooledCap)
	sc.rows = memlife.ReuseCap(sc.rows, bp128MaxPooledCap)
	return true
}

func bp128PackedBytes(n int, bw uint8) int {
	return bp128.PackedBytes(n, bw)
}

func bp128Pack(dst []byte, vals []uint32, bw uint8) int {
	return bp128.Pack(dst, vals, bw)
}

func bp128ValidatePadding(src []byte, n int, bw uint8) bool {
	return bp128.ValidatePadding(src, n, bw)
}

func bp128UnpackSlice(src []byte, dst []uint32, start, n int, bw uint8) {
	bp128.UnpackSlice(src, dst, start, n, bw)
}

func bp128UnpackDeltaChunk(deltaSrc []byte, dst []uint32, off, chunk int, tileBW uint8) {
	bp128.UnpackDeltaChunk(deltaSrc, dst, off, chunk, tileBW)
}

func bp128BitWidth(v uint32) uint8 {
	return bp128.BitWidth(v)
}

func rowOfPostingMask(m Mask) int {
	return int(m.Chunk)*64 + bits.TrailingZeros64(m.Bits)
}

func rowToPostingMask(row int) Mask {
	return Mask{Chunk: uint8(row >> 6), Bits: uint64(1) << uint(row&63)}
}

func validLiveRow(live *[TileChunks]uint64, row int) bool {
	return live != nil && row < TileRows &&
		live[row>>6]&(uint64(1)<<uint(row&63)) != 0
}

func validLiveMultiMask(live *[TileChunks]uint64, chunk int, mask uint64) bool {
	return live != nil && chunk < TileChunks &&
		bits.OnesCount64(mask) > 1 && mask&^live[chunk] == 0
}

func (p *indexTermLeafDerivedPosting) bp128Row() uint16 {
	return uint16(rowOfPostingMask(p.direct[0]))
}

func bp128MaxTileDelta(postings []indexTermLeafDerivedPosting) uint32 {
	var maxDelta uint32
	for i := 1; i < len(postings); i++ {
		if delta := postings[i].tileID - postings[i-1].tileID - 1; delta > maxDelta {
			maxDelta = delta
		}
	}
	return maxDelta
}

func bp128Direct1Stats(postings []indexTermLeafDerivedPosting) (tileBW, rowBW uint8, minRow uint16, contiguous bool) {
	firstRow := postings[0].bp128Row()
	minR, maxR := firstRow, firstRow
	for i := 1; i < len(postings); i++ {
		r := postings[i].bp128Row()
		minR = min(minR, r)
		maxR = max(maxR, r)
	}
	maxDelta := bp128MaxTileDelta(postings)
	return bp128BitWidth(maxDelta), bp128BitWidth(uint32(maxR - minR)), minR, maxDelta == 0
}

func bp128DirectN1Stats(postings []indexTermLeafDerivedPosting) (tileBW uint8, flags byte, contiguous bool) {
	firstMask := postings[0].direct[0]
	sameChunk, sameMask := true, true
	for i := 1; i < len(postings); i++ {
		m := postings[i].direct[0]
		if m.Chunk != firstMask.Chunk {
			sameChunk, sameMask = false, false
		} else if m.Bits != firstMask.Bits {
			sameMask = false
		}
	}
	if sameChunk {
		flags |= bp128FlagSameChunk
	}
	if sameMask {
		flags |= bp128FlagSameMask
	}
	maxDelta := bp128MaxTileDelta(postings)
	return bp128BitWidth(maxDelta), flags, maxDelta == 0
}

func bp128EquivalentUvarintBytes(postings []indexTermLeafDerivedPosting) int {
	total := 0
	var prev uint32
	for i := range postings {
		delta := uint64(postings[i].tileID)
		if i != 0 {
			delta = uint64(postings[i].tileID - prev - 1)
		}
		total += indexTermLeafPostingBytes(&postings[i], delta)
		prev = postings[i].tileID
	}
	return total
}

func bp128Direct1Size(baseTile uint32, count int, tileBW, rowBW uint8) int {
	return 1 + uvarintBytes(uint64(baseTile)) + 2 +
		bp128PackedBytes(count-1, tileBW) +
		2 + bp128PackedBytes(count, rowBW)
}

func bp128DirectN1Size(baseTile uint32, count int, tileBW, flags byte) int {
	size := 1 + uvarintBytes(uint64(baseTile)) + 2 +
		bp128PackedBytes(count-1, tileBW)
	if flags&bp128FlagSameChunk != 0 {
		size++
	} else {
		size += count
	}
	if flags&bp128FlagSameMask != 0 {
		size += 8
	} else {
		size += count * 8
	}
	return size
}

// selectIndexTermLeafBP128Block chooses a BP128 posting block for non-contiguous
// all-Direct1 or all-DirectN(count=1) lists strictly when it saves bytes over
// per-posting uvarints.
func selectIndexTermLeafBP128Block(postings []indexTermLeafDerivedPosting) byte {
	n := len(postings)
	if n < 2 {
		return indexTermLeafNoDirectBlock
	}
	first := &postings[0]
	switch {
	case first.kind == indexTermLeafDirect1:
		for i := 1; i < n; i++ {
			if postings[i].kind != indexTermLeafDirect1 {
				return indexTermLeafNoDirectBlock
			}
		}
		tileBW, rowBW, _, contiguous := bp128Direct1Stats(postings)
		if contiguous {
			return indexTermLeafNoDirectBlock
		}
		if bp128Direct1Size(first.tileID, n, tileBW, rowBW) < bp128EquivalentUvarintBytes(postings) {
			return indexTermLeafDirect1BP128
		}
		return indexTermLeafNoDirectBlock

	case first.kind == indexTermLeafDirectN && first.directCount == 1:
		for i := 1; i < n; i++ {
			if postings[i].kind != indexTermLeafDirectN || postings[i].directCount != 1 {
				return indexTermLeafNoDirectBlock
			}
		}
		tileBW, flags, contiguous := bp128DirectN1Stats(postings)
		if contiguous {
			return indexTermLeafNoDirectBlock
		}
		if bp128DirectN1Size(first.tileID, n, tileBW, flags) < bp128EquivalentUvarintBytes(postings) {
			return indexTermLeafDirectN1BP128
		}
		return indexTermLeafNoDirectBlock
	default:
		return indexTermLeafNoDirectBlock
	}
}

func indexTermLeafBP128BlockBytes(kind byte, postings []indexTermLeafDerivedPosting) int {
	n := len(postings)
	baseTile := postings[0].tileID
	if kind == indexTermLeafDirect1BP128 {
		tileBW, rowBW, _, _ := bp128Direct1Stats(postings)
		return bp128Direct1Size(baseTile, n, tileBW, rowBW)
	}
	tileBW, flags, _ := bp128DirectN1Stats(postings)
	return bp128DirectN1Size(baseTile, n, tileBW, flags)
}

func bp128SliceBuf(stack []uint32, pooled *[]uint32, n int) []uint32 {
	if n <= len(stack) {
		return stack[:n]
	}
	if cap(*pooled) < n {
		*pooled = make([]uint32, n)
		return *pooled
	}
	*pooled = (*pooled)[:n]
	return *pooled
}

func appendIndexTermLeafBP128Block(dst []byte, position int, kind byte, postings []indexTermLeafDerivedPosting) int {
	n := len(postings)
	dst[position] = kind
	position++
	position += putIndexTermLeafUvarint(dst[position:], uint64(postings[0].tileID))

	// Reuse a pointer-free stack buffer for common lists and a bounded pool for
	// larger lists (> 256 postings) to keep BP128 leaf emission zero-alloc warm.
	var stackDeltas [256]uint32
	var sc *bp128PackScratch
	if n-1 > len(stackDeltas) {
		sc = bp128PackScratchPool.Get()
		defer bp128PackScratchPool.Put(sc)
	}
	var pooledDeltas *[]uint32
	if sc != nil {
		pooledDeltas = &sc.deltas
	}
	deltas := bp128SliceBuf(stackDeltas[:], pooledDeltas, n-1)
	for i := 1; i < n; i++ {
		deltas[i-1] = postings[i].tileID - postings[i-1].tileID - 1
	}

	if kind == indexTermLeafDirect1BP128 {
		tileBW, rowBW, minRow, _ := bp128Direct1Stats(postings)
		dst[position] = tileBW
		dst[position+1] = rowBW
		position += 2
		position += bp128Pack(dst[position:], deltas, tileBW)
		binary.LittleEndian.PutUint16(dst[position:position+2], minRow)
		position += 2
		if rowBW > 0 {
			var stackRows [256]uint32
			var pooledRows *[]uint32
			if n > len(stackRows) {
				if sc == nil {
					sc = bp128PackScratchPool.Get()
					defer bp128PackScratchPool.Put(sc)
				}
				pooledRows = &sc.rows
			}
			rows := bp128SliceBuf(stackRows[:], pooledRows, n)
			for i := range n {
				rows[i] = uint32(postings[i].bp128Row() - minRow)
			}
			position += bp128Pack(dst[position:], rows, rowBW)
		}
		return position
	}

	tileBW, flags, _ := bp128DirectN1Stats(postings)
	dst[position] = tileBW
	dst[position+1] = flags
	position += 2
	position += bp128Pack(dst[position:], deltas, tileBW)
	if flags&bp128FlagSameChunk != 0 {
		dst[position] = postings[0].direct[0].Chunk
		position++
	} else {
		for i := range n {
			dst[position] = postings[i].direct[0].Chunk
			position++
		}
	}
	if flags&bp128FlagSameMask != 0 {
		binary.LittleEndian.PutUint64(dst[position:position+8], postings[0].direct[0].Bits)
		position += 8
	} else {
		for i := range n {
			binary.LittleEndian.PutUint64(dst[position:position+8], postings[i].direct[0].Bits)
			position += 8
		}
	}
	return position
}

func (v View) admitBP128Block(position, end, count int) bool {
	if count < 2 || position+4 > end {
		return false
	}
	kind := v.encoded[position]
	position++
	base, n := canonicalPostingUvarint(v.encoded[position:end])
	if n <= 0 || base > uint64(^uint32(0)) {
		return false
	}
	position += n
	if position+2 > end {
		return false
	}
	tileBW := v.encoded[position]
	meta := v.encoded[position+1]
	position += 2
	// tileBW == 0 means contiguous (must use Direct1Contiguous / DirectN1Contiguous).
	if tileBW == 0 || tileBW > 32 {
		return false
	}
	deltaBytes := bp128PackedBytes(count-1, tileBW)
	if position+deltaBytes > end {
		return false
	}
	deltaSrc := v.encoded[position : position+deltaBytes]
	if !bp128ValidatePadding(deltaSrc, count-1, tileBW) {
		return false
	}
	position += deltaBytes

	// Validate canonical tileBW and uint32 tileID monotonicity without heap
	// allocation using a 128-entry stack buffer.
	var batch [128]uint32
	var maxDelta uint32
	prevTile := uint64(base)
	uvarintTotal := 1 + uvarintBytes(base)
	for off := 0; off < count-1; off += len(batch) {
		chunk := min(len(batch), count-1-off)
		bp128UnpackSlice(deltaSrc, batch[:chunk], off, chunk, tileBW)
		for i := range chunk {
			d := batch[i]
			if d > maxDelta {
				maxDelta = d
			}
			prevTile += 1 + uint64(d)
			if prevTile > uint64(^uint32(0)) {
				return false
			}
			uvarintTotal += 1 + uvarintBytes(uint64(d))
		}
	}
	if bp128BitWidth(maxDelta) != tileBW {
		return false
	}

	if kind == indexTermLeafDirect1BP128 {
		rowBW := meta
		if rowBW > 12 || position+2 > end {
			return false
		}
		minRow := binary.LittleEndian.Uint16(v.encoded[position : position+2])
		position += 2
		if int(minRow) >= TileRows {
			return false
		}
		rowBytes := bp128PackedBytes(count, rowBW)
		if position+rowBytes != end {
			return false
		}
		rowSrc := v.encoded[position : position+rowBytes]
		if !bp128ValidatePadding(rowSrc, count, rowBW) {
			return false
		}
		// Total equivalent uvarint bytes: each Direct1 adds 2 row bytes.
		if bp128Direct1Size(uint32(base), count, tileBW, rowBW) >= uvarintTotal+count*2 {
			return false
		}

		// Verify canonical rowBW and liveness of every (tileID, row).
		var maxRowOff uint32
		var rowBatch [128]uint32
		tile := uint32(base)
		for off := 0; off < count; off += len(batch) {
			chunk := min(len(batch), count-off)
			bp128UnpackDeltaChunk(deltaSrc, batch[:], off, chunk, tileBW)
			if rowBW > 0 {
				bp128UnpackSlice(rowSrc, rowBatch[:chunk], off, chunk, rowBW)
			} else {
				clear(rowBatch[:chunk])
			}
			for i := range chunk {
				if off+i > 0 {
					tile += 1 + batch[i]
				}
				rOff := rowBatch[i]
				if rOff > maxRowOff {
					maxRowOff = rOff
				}
				row := int(minRow) + int(rOff)
				if row >= TileRows || !validLiveRow(v.live(tile), row) {
					return false
				}
			}
		}
		return bp128BitWidth(maxRowOff) == rowBW
	}

	// indexTermLeafDirectN1BP128
	flags := meta
	if flags&^bp128KnownFlags != 0 {
		return false
	}
	sameChunk := flags&bp128FlagSameChunk != 0
	sameMask := flags&bp128FlagSameMask != 0
	if sameMask && !sameChunk {
		return false
	}
	chunkBytes := count
	if sameChunk {
		chunkBytes = 1
	}
	maskBytes := count * 8
	if sameMask {
		maskBytes = 8
	}
	if position+chunkBytes+maskBytes != end {
		return false
	}
	chunks := v.encoded[position : position+chunkBytes]
	masks := v.encoded[position+chunkBytes : end]
	if bp128DirectN1Size(uint32(base), count, tileBW, flags) >= uvarintTotal+count*10 {
		return false
	}

	firstChunk := int(chunks[0])
	firstMask := binary.LittleEndian.Uint64(masks[0:8])
	allSameChunk := true
	allSameMask := true
	tile := uint32(base)
	for off := 0; off < count; off += len(batch) {
		chunk := min(len(batch), count-off)
		bp128UnpackDeltaChunk(deltaSrc, batch[:], off, chunk, tileBW)
		for i := range chunk {
			idx := off + i
			if idx > 0 {
				tile += 1 + batch[i]
			}
			ch := firstChunk
			if !sameChunk {
				ch = int(chunks[idx])
				if ch != firstChunk {
					allSameChunk = false
				}
			}
			m := firstMask
			if !sameMask {
				m = binary.LittleEndian.Uint64(masks[idx*8 : idx*8+8])
				if ch != firstChunk || m != firstMask {
					allSameMask = false
				}
			}
			if !validLiveMultiMask(v.live(tile), ch, m) {
				return false
			}
		}
	}
	if !sameChunk && allSameChunk {
		return false
	}
	if !sameMask && allSameMask {
		return false
	}
	return true
}

// isCanonicalBP128Candidate returns true if an uncompressed fallback list of
// all-Direct1 or all-DirectN1 postings would have been strictly smaller as a
// BP128 block (enforcing unique canonical serialization in Open).
func isCanonicalBP128Candidate(
	baseTile uint32,
	count int,
	allDirect1, allDirectN1 bool,
	maxTileDelta uint32,
	minRow, maxRow uint16,
	sameChunk, sameMask bool,
	uvarintTotal int,
) bool {
	if count < 2 || maxTileDelta == 0 {
		return false
	}
	tileBW := bp128BitWidth(maxTileDelta)
	if allDirect1 {
		rowBW := bp128BitWidth(uint32(maxRow - minRow))
		return bp128Direct1Size(baseTile, count, tileBW, rowBW) < uvarintTotal
	}
	if allDirectN1 {
		var flags byte
		if sameChunk {
			flags |= bp128FlagSameChunk
		}
		if sameMask {
			flags |= bp128FlagSameMask
		}
		return bp128DirectN1Size(baseTile, count, tileBW, flags) < uvarintTotal
	}
	return false
}

// bp128DirectBlockHeader parses an already-admitted BP128 block header.
type bp128DirectBlockHeader struct {
	kind     byte
	baseTile uint32
	tileBW   uint8
	rowBW    uint8
	flags    byte
	minRow   uint16
	deltaSrc []byte
	rowSrc   []byte
	chunks   []byte
	masks    []byte
}

func parseTrustedBP128Block(encoded []byte, position, count int) bp128DirectBlockHeader {
	kind := encoded[position]
	position++
	base, n := trustedPostingUvarint(encoded[position:])
	position += n
	tileBW := encoded[position]
	meta := encoded[position+1]
	position += 2
	deltaBytes := bp128PackedBytes(count-1, tileBW)
	h := bp128DirectBlockHeader{
		kind:     kind,
		baseTile: uint32(base),
		tileBW:   tileBW,
		deltaSrc: encoded[position : position+deltaBytes],
	}
	position += deltaBytes
	if kind == indexTermLeafDirect1BP128 {
		h.rowBW = meta
		h.minRow = binary.LittleEndian.Uint16(encoded[position : position+2])
		position += 2
		rowBytes := bp128PackedBytes(count, h.rowBW)
		h.rowSrc = encoded[position : position+rowBytes]
		return h
	}
	h.flags = meta
	if h.flags&bp128FlagSameChunk != 0 {
		h.chunks = encoded[position : position+1]
		position++
	} else {
		h.chunks = encoded[position : position+count]
		position += count
	}
	if h.flags&bp128FlagSameMask != 0 {
		h.masks = encoded[position : position+8]
	} else {
		h.masks = encoded[position : position+count*8]
	}
	return h
}

// ForEachBP128 invokes fn in ascending tile order using caller-supplied
// pointer-free scratch buffers (0 B/0 allocs warm, full 128-wide SIMD unpack).
// Returns false if b is not a BP128 block.
func (b DirectBlockView) ForEachBP128(
	tileScratch, rowScratch *[128]uint32,
	fn func(tileID uint32, mask Mask) bool,
) bool {
	if !isIndexTermLeafBP128Block(b.kind) || b.count == 0 {
		return false
	}
	count := int(b.count)
	h := parseTrustedBP128Block(b.payload, 0, count)
	tile := h.baseTile
	if h.kind == indexTermLeafDirect1BP128 {
		for off := 0; off < count; off += 128 {
			chunk := min(128, count-off)
			bp128UnpackDeltaChunk(h.deltaSrc, tileScratch[:], off, chunk, h.tileBW)
			if h.rowBW > 0 {
				bp128UnpackSlice(h.rowSrc, rowScratch[:chunk], off, chunk, h.rowBW)
				for i := range chunk {
					if off+i > 0 {
						tile += 1 + tileScratch[i]
					}
					row := int(h.minRow) + int(rowScratch[i])
					if !fn(tile, rowToPostingMask(row)) {
						return true
					}
				}
			} else {
				sameMask := rowToPostingMask(int(h.minRow))
				for i := range chunk {
					if off+i > 0 {
						tile += 1 + tileScratch[i]
					}
					if !fn(tile, sameMask) {
						return true
					}
				}
			}
		}
		return true
	}

	sameChunk := h.flags&bp128FlagSameChunk != 0
	sameMask := h.flags&bp128FlagSameMask != 0
	sharedChunk := h.chunks[0]
	var sharedMask uint64
	if sameMask {
		sharedMask = binary.LittleEndian.Uint64(h.masks[0:8])
	}
	for off := 0; off < count; off += 128 {
		chunk := min(128, count-off)
		bp128UnpackDeltaChunk(h.deltaSrc, tileScratch[:], off, chunk, h.tileBW)
		for i := range chunk {
			idx := off + i
			if idx > 0 {
				tile += 1 + tileScratch[i]
			}
			ch := sharedChunk
			if !sameChunk {
				ch = h.chunks[idx]
			}
			m := sharedMask
			if !sameMask {
				m = binary.LittleEndian.Uint64(h.masks[idx*8 : idx*8+8])
			}
			if !fn(tile, Mask{Chunk: ch, Bits: m}) {
				return true
			}
		}
	}
	return true
}

func openIndexTermLeafBP128Block(encoded []byte, position int, count uint16) DirectBlockView {
	h := parseTrustedBP128Block(encoded, position, int(count))
	end := position + 1 + uvarintBytes(uint64(h.baseTile)) + 2 + len(h.deltaSrc)
	if h.kind == indexTermLeafDirect1BP128 {
		end += 2 + len(h.rowSrc)
	} else {
		end += len(h.chunks) + len(h.masks)
	}
	return DirectBlockView{
		payload: encoded[position:end:end],
		base:    h.baseTile,
		count:   count,
		kind:    h.kind,
	}
}

// bp128IterCursor streams an admitted BP128 posting block in pointer-free
// (noscan) L1-resident batches of bp128IterBatch elements with 0 B/0 allocs warm.
type bp128IterCursor struct {
	deltas    [bp128IterBatch]uint32
	rows      [bp128IterBatch]uint32
	deltaOff  uint32
	rowOff    uint32
	chunksOff uint32
	masksOff  uint32
	tile      uint32
	idx       int32
	count     int32
	bufPos    uint8
	bufLen    uint8
	kind      byte
	tileBW    uint8
	rowBW     uint8
	flags     byte
	minRow    uint16
}

func newBP128IterCursor(encoded []byte, position, count int) bp128IterCursor {
	kind := encoded[position]
	pos := position + 1
	base, n := trustedPostingUvarint(encoded[pos:])
	pos += n
	tileBW := encoded[pos]
	meta := encoded[pos+1]
	pos += 2
	deltaOff := uint32(pos)
	pos += bp128PackedBytes(count-1, tileBW)
	c := bp128IterCursor{
		deltaOff: deltaOff,
		tile:     uint32(base),
		count:    int32(count),
		kind:     kind,
		tileBW:   tileBW,
	}
	if kind == indexTermLeafDirect1BP128 {
		c.rowBW = meta
		c.minRow = binary.LittleEndian.Uint16(encoded[pos : pos+2])
		c.rowOff = uint32(pos + 2)
		return c
	}
	c.flags = meta
	c.chunksOff = uint32(pos)
	if c.flags&bp128FlagSameChunk != 0 {
		pos++
	} else {
		pos += count
	}
	c.masksOff = uint32(pos)
	return c
}

func (c *bp128IterCursor) refill(encoded []byte) {
	chunk := min(bp128IterBatch, int(c.count-c.idx))
	deltaEnd := int(c.deltaOff) + bp128PackedBytes(int(c.count)-1, c.tileBW)
	deltaSrc := encoded[c.deltaOff:deltaEnd]
	bp128UnpackDeltaChunk(deltaSrc, c.deltas[:], int(c.idx), chunk, c.tileBW)
	if c.kind == indexTermLeafDirect1BP128 {
		if c.rowBW > 0 {
			rowEnd := int(c.rowOff) + bp128PackedBytes(int(c.count), c.rowBW)
			bp128UnpackSlice(encoded[c.rowOff:rowEnd], c.rows[:chunk], int(c.idx), chunk, c.rowBW)
		} else {
			clear(c.rows[:chunk])
		}
	}
	c.bufPos = 0
	c.bufLen = uint8(chunk)
}

func (c *bp128IterCursor) nextMask(encoded []byte) (tileID uint32, mask Mask, rows uint16, ok bool) {
	if c.idx >= c.count {
		return 0, Mask{}, 0, false
	}
	if c.bufPos >= c.bufLen {
		c.refill(encoded)
	}
	if c.idx > 0 {
		c.tile += 1 + c.deltas[c.bufPos]
	}
	tileID = c.tile
	if c.kind == indexTermLeafDirect1BP128 {
		row := int(c.minRow) + int(c.rows[c.bufPos])
		mask = rowToPostingMask(row)
		rows = 1
	} else {
		ch := encoded[c.chunksOff]
		if c.flags&bp128FlagSameChunk == 0 {
			ch = encoded[int(c.chunksOff)+int(c.idx)]
		}
		var m uint64
		if c.flags&bp128FlagSameMask != 0 {
			m = binary.LittleEndian.Uint64(encoded[c.masksOff : c.masksOff+8])
		} else {
			off := int(c.masksOff) + int(c.idx)*8
			m = binary.LittleEndian.Uint64(encoded[off : off+8])
		}
		mask = Mask{Chunk: ch, Bits: m}
		rows = uint16(bits.OnesCount64(m))
	}
	c.idx++
	c.bufPos++
	return tileID, mask, rows, true
}

// seekMask returns the first posting at or after target. Postings in between
// are stepped over by their tile deltas alone.
func (c *bp128IterCursor) seekMask(encoded []byte, target uint32) (tileID uint32, mask Mask, ok bool) {
	for c.idx < c.count {
		if c.bufPos >= c.bufLen {
			c.refill(encoded)
		}
		tile, at := c.tile, int(c.bufPos)
		deltas := c.deltas[:c.bufLen]
		if c.idx == 0 && tile < target {
			at++ // The first posting's tile is the block's base.
		}
		if c.idx != 0 || at != 0 {
			for at < len(deltas) {
				next := tile + 1 + deltas[at]
				if next >= target {
					break
				}
				tile = next
				at++
			}
		}
		c.idx += int32(at - int(c.bufPos))
		c.bufPos = uint8(at)
		c.tile = tile
		if at < len(deltas) {
			tileID, mask, _, ok = c.nextMask(encoded)
			return tileID, mask, ok
		}
	}
	return 0, Mask{}, false
}

func isIndexTermLeafBP128Block(kind byte) bool {
	return kind == indexTermLeafDirect1BP128 || kind == indexTermLeafDirectN1BP128
}
