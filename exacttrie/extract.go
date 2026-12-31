package exacttrie

import (
	"bytes"
	"math/bits"
)

// ExtractScratch holds reusable zero-copy extraction state for one goroutine.
type ExtractScratch struct {
	vals        [MaxCols][]byte
	presentMask uint64
	keyBuf      []byte
}

// RawValue returns the borrowed zero-copy JSON slice extracted for leaf column col.
func (s *ExtractScratch) RawValue(col int) []byte {
	return s.vals[col]
}

// PresentMask returns the 64-bit presence mask from the most recent extraction.
func (s *ExtractScratch) PresentMask() uint64 {
	return s.presentMask
}

// ExtractFieldsInto extracts all unique indexed leaf JSON values in a single
// recursive trie pass over raw (supporting top-level and nested paths, RFC 6901
// escapes, JSON-escaped object keys, and canonical array indices).
// Returned slices borrow raw directly. Warm calls execute with 0 B/op, 0 allocs/op.
func (p *Plan) ExtractFieldsInto(raw []byte, sc *ExtractScratch) (uint64, error) {
	if p == nil || sc == nil {
		return 0, ErrInvalidSpec
	}
	sc.presentMask = 0
	if p.colCount == 0 {
		return 0, nil
	}
	pos := skipJSONWS(raw, 0)
	if pos >= len(raw) {
		return 0, ErrMalformedJSON
	}
	switch raw[pos] {
	case '{':
		end, err := p.extractObject(raw, pos, 0, 0, sc)
		if err != nil {
			return 0, err
		}
		if skipJSONWS(raw, end) != len(raw) {
			return 0, ErrMalformedJSON
		}
	case '[':
		end, err := p.extractArray(raw, pos, 0, 0, sc)
		if err != nil {
			return 0, err
		}
		if skipJSONWS(raw, end) != len(raw) {
			return 0, ErrMalformedJSON
		}
	default:
		// Validate single scalar/malformed root cleanly.
		end, err := skipJSONValue(raw, pos, 0)
		if err != nil || skipJSONWS(raw, end) != len(raw) {
			return 0, ErrMalformedJSON
		}
	}
	return sc.presentMask, nil
}

func (p *Plan) extractChildValue(raw []byte, pos int, childIdx int32, depth int, sc *ExtractScratch) (int, error) {
	if pos >= len(raw) {
		return 0, ErrMalformedJSON
	}
	if childIdx < 0 {
		return skipJSONValue(raw, pos, depth+1)
	}
	child := &p.trieNodes[childIdx]
	vStart := pos
	var err error
	if child.edgeCount > 0 && raw[pos] == '{' {
		pos, err = p.extractObject(raw, pos, childIdx, depth+1, sc)
	} else if child.edgeCount > 0 && raw[pos] == '[' {
		pos, err = p.extractArray(raw, pos, childIdx, depth+1, sc)
	} else {
		pos, err = skipJSONValue(raw, pos, depth+1)
	}
	if err != nil {
		return 0, err
	}
	if child.leafCol >= 0 {
		col := uint(child.leafCol)
		sc.vals[col] = raw[vStart:pos]
		sc.presentMask |= uint64(1) << col
	}
	return pos, nil
}

func (p *Plan) extractObject(raw []byte, pos int, nodeIdx int32, depth int, sc *ExtractScratch) (int, error) {
	if depth >= MaxDepth {
		return 0, ErrMalformedJSON
	}
	node := &p.trieNodes[nodeIdx]
	pos = skipJSONWS(raw, pos+1)
	if pos >= len(raw) {
		return 0, ErrMalformedJSON
	}
	if raw[pos] == '}' {
		return pos + 1, nil
	}
	for {
		if pos >= len(raw) || raw[pos] != '"' {
			return 0, ErrMalformedJSON
		}
		keyBytes, nextPos, err := readJSONKey(raw, pos, &sc.keyBuf)
		if err != nil {
			return 0, err
		}
		pos = skipJSONWS(raw, nextPos)
		if pos >= len(raw) || raw[pos] != ':' {
			return 0, ErrMalformedJSON
		}
		pos = skipJSONWS(raw, pos+1)
		if pos >= len(raw) {
			return 0, ErrMalformedJSON
		}
		childIdx := int32(-1)
		if node.lenMask&tokLenBit(len(keyBytes)) != 0 {
			if node.hashMask != 0 {
				slot := fnvHash(keyBytes) & node.hashMask
				for {
					entry := p.edgeHash[node.hashOff+slot]
					if entry == 0 {
						break
					}
					e := &p.trieEdges[entry-1]
					if bytes.Equal(p.tokenArena[e.tokOff:e.tokOff+e.tokLen], keyBytes) {
						childIdx = e.child
						break
					}
					slot = (slot + 1) & node.hashMask
				}
			} else {
				for ei := node.edgeStart; ei < node.edgeStart+node.edgeCount; ei++ {
					e := &p.trieEdges[ei]
					if bytes.Equal(p.tokenArena[e.tokOff:e.tokOff+e.tokLen], keyBytes) {
						childIdx = e.child
						break
					}
				}
			}
		}
		pos, err = p.extractChildValue(raw, pos, childIdx, depth, sc)
		if err != nil {
			return 0, err
		}
		pos = skipJSONWS(raw, pos)
		if pos >= len(raw) {
			return 0, ErrMalformedJSON
		}
		if raw[pos] == ',' {
			pos = skipJSONWS(raw, pos+1)
			continue
		}
		if raw[pos] == '}' {
			return pos + 1, nil
		}
		return 0, ErrMalformedJSON
	}
}

func (p *Plan) extractArray(raw []byte, pos int, nodeIdx int32, depth int, sc *ExtractScratch) (int, error) {
	if depth >= MaxDepth {
		return 0, ErrMalformedJSON
	}
	node := &p.trieNodes[nodeIdx]
	pos = skipJSONWS(raw, pos+1)
	if pos >= len(raw) {
		return 0, ErrMalformedJSON
	}
	if raw[pos] == ']' {
		return pos + 1, nil
	}
	arrIdx := int32(0)
	endEdge := node.edgeStart + node.edgeCount
	for {
		childIdx := int32(-1)
		for ei := node.edgeStart; ei < endEdge; ei++ {
			if p.trieEdges[ei].arrayIdx == arrIdx {
				childIdx = p.trieEdges[ei].child
				break
			}
		}
		var err error
		pos, err = p.extractChildValue(raw, pos, childIdx, depth, sc)
		if err != nil {
			return 0, err
		}
		arrIdx++
		pos = skipJSONWS(raw, pos)
		if pos >= len(raw) {
			return 0, ErrMalformedJSON
		}
		if raw[pos] == ',' {
			pos = skipJSONWS(raw, pos+1)
			if pos >= len(raw) {
				return 0, ErrMalformedJSON
			}
			continue
		}
		if raw[pos] == ']' {
			return pos + 1, nil
		}
		return 0, ErrMalformedJSON
	}
}

// ComputeChangedMask compares extracted old and new fields and returns the
// 64-bit mask of columns whose presence or raw JSON bytes changed.
func (p *Plan) ComputeChangedMask(oldSc, newSc *ExtractScratch) uint64 {
	changed := oldSc.presentMask ^ newSc.presentMask
	both := oldSc.presentMask & newSc.presentMask
	for both != 0 {
		c := bits.TrailingZeros64(both)
		if !bytes.Equal(oldSc.vals[c], newSc.vals[c]) {
			changed |= uint64(1) << uint(c)
		}
		both &= both - 1
	}
	return changed
}
