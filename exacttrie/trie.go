package exacttrie

import (
	"bytes"
	"errors"
	"strconv"

	"github.com/thesyncim/vibetin/termleaf"
)

const (
	// MaxCols is the maximum number of unique leaf JSON paths tracked by one
	// Plan (exact 1:1 with a uint64 dirty-column bitmask).
	MaxCols = 64

	// MaxDepth caps nested JSON pointer depth to fail closed on pathological
	// inputs without risking unbounded stack recursion.
	MaxDepth = 32

	// MaxIndexColumns is the maximum number of columns in one compound index.
	MaxIndexColumns = termleaf.MaxComponents

	termVersion    = byte(termleaf.DevelopmentFormatVersion)
	termTerminator = byte(0)
)

var (
	// ErrInvalidSpec reports a malformed RFC 6901 JSON pointer or empty/over-wide index spec.
	ErrInvalidSpec = errors.New("exacttrie: invalid exact index pointer spec")

	// ErrTooManyCols reports more than MaxCols unique indexed leaf paths.
	ErrTooManyCols = errors.New("exacttrie: exact index plan exceeds 64 unique columns")

	// ErrMalformedJSON reports malformed or excessively nested JSON input.
	ErrMalformedJSON = errors.New("exacttrie: malformed JSON for exact index extraction")

	// ErrTermTooLarge reports a scalar component or compound term that cannot
	// be encoded within termleaf.MaxKeyBytes.
	ErrTermTooLarge = errors.New("exacttrie: exact term exceeds canonical key bound")
)

type trieEdge struct {
	tokOff   uint32
	tokLen   uint32
	arrayIdx int32 // >= 0 when token is a canonical non-negative array index, else -1
	child    int32
}

type trieNode struct {
	edgeStart uint32
	edgeCount uint32
	hashOff   uint32 // offset into Plan.edgeHash (0 when hashMask == 0)
	hashMask  uint32 // power-of-2 minus 1 when hash-indexed, else 0
	lenMask   uint64 // bit min(len(tok), 63) for every outgoing edge
	leafCol   int8   // -1 if internal-only, else 0..63
}

type dagNode struct {
	parent int32 // -1 for root (version byte)
	col    uint8 // leaf column appended by this edge
	shared bool  // true if used as a parent or terminal of multiple indexes
	_      [2]byte
}

type planIndex struct {
	colMask uint64
	arity   uint8
	cols    [MaxIndexColumns]uint8
	dagPath [MaxIndexColumns]int32
}

// Plan is an immutable, pre-compiled static field-path prefix trie and
// shared-prefix canonical-term DAG covering all exact indexes of a table.
//
// Thread-safety: once compiled by [Compile], a Plan is strictly read-only and
// safe for concurrent use across writers and readers (each caller supplies its
// own [ExtractScratch] or [TermScratch]). Zero unsafe, zero background
// goroutines, zero hot-path string/map allocations.
type Plan struct {
	colCount   int
	indexCount int
	flatOnly   bool
	tokenArena []byte
	trieNodes  []trieNode
	trieEdges  []trieEdge
	edgeHash   []int32 // 1-based index into trieEdges (0 = empty)
	dagNodes   []dagNode
	indexes    []planIndex
}

func fnvHash[T ~string | ~[]byte](s T) uint32 {
	h := uint32(2166136261)
	for i := range len(s) {
		h = (h ^ uint32(s[i])) * 16777619
	}
	return h
}

func tokLenBit(n int) uint64 {
	if n >= 64 {
		return uint64(1) << 63
	}
	return uint64(1) << uint(n)
}

// TypedKind identifies the scalar type stored in a [TypedColumn].
type TypedKind uint8

const (
	TypedNull TypedKind = iota
	TypedBool
	TypedInt64
	TypedFloat64
	TypedText
	TypedBytes
)

// TypedColumn carries one pre-extracted flat top-level scalar column value for
// zero-JSON-parse exact-index term encoding.
type TypedColumn struct {
	Name  string
	Kind  TypedKind
	I64   int64
	F64   float64
	Bool  bool
	Text  string
	Bytes []byte
}

// IsFlatOnly reports whether every indexed path in p is a single-segment
// top-level JSON object key eligible for direct typed-column encoding.
func (p *Plan) IsFlatOnly() bool {
	return p != nil && p.flatOnly
}

// TopLevelColID resolves a top-level column name to its compact trie leaf ID
// (0..63). Returns (-1, false) if name is not indexed or p has nested paths.
func (p *Plan) TopLevelColID(name string) (int, bool) {
	if p == nil || !p.flatOnly || len(p.trieNodes) == 0 {
		return -1, false
	}
	root := &p.trieNodes[0]
	if root.lenMask&tokLenBit(len(name)) == 0 {
		return -1, false
	}
	if root.hashMask != 0 {
		slot := fnvHash(name) & root.hashMask
		for {
			entry := p.edgeHash[root.hashOff+slot]
			if entry == 0 {
				return -1, false
			}
			e := &p.trieEdges[entry-1]
			tok := p.tokenArena[e.tokOff : e.tokOff+e.tokLen]
			if len(tok) == len(name) && string(tok) == name {
				child := &p.trieNodes[e.child]
				if child.leafCol >= 0 {
					return int(child.leafCol), true
				}
				return -1, false
			}
			slot = (slot + 1) & root.hashMask
		}
	}
	end := root.edgeStart + root.edgeCount
	for ei := root.edgeStart; ei < end; ei++ {
		e := &p.trieEdges[ei]
		tok := p.tokenArena[e.tokOff : e.tokOff+e.tokLen]
		if len(tok) == len(name) && string(tok) == name {
			child := &p.trieNodes[e.child]
			if child.leafCol >= 0 {
				return int(child.leafCol), true
			}
		}
	}
	return -1, false
}

// ColCount returns the number of unique indexed leaf JSON paths (0..64).
func (p *Plan) ColCount() int {
	if p == nil {
		return 0
	}
	return p.colCount
}

// IndexCount returns the number of physical exact indexes compiled into p.
func (p *Plan) IndexCount() int {
	if p == nil {
		return 0
	}
	return p.indexCount
}

// DAGNodeCount returns the number of prefix-shared DAG nodes (excluding root).
func (p *Plan) DAGNodeCount() int {
	if p == nil || len(p.dagNodes) <= 1 {
		return 0
	}
	return len(p.dagNodes) - 1
}

// ColMask returns the 64-bit column mask referenced by indexID.
func (p *Plan) ColMask(indexID int) uint64 {
	return p.indexes[indexID].colMask
}

// Arity returns the number of columns declared for indexID.
func (p *Plan) Arity(indexID int) int {
	return int(p.indexes[indexID].arity)
}

type trieBuildNode struct {
	leafCol int8
	edges   []trieBuildEdge
}

type trieBuildEdge struct {
	token    []byte
	arrayIdx int32
	child    int32
}

// Compile compiles exact index specs (each a slice of 1..MaxIndexColumns RFC
// 6901 JSON pointers supporting ~0/~1 escapes, up to MaxCols unique leaf paths)
// into a static flat prefix trie and shared-prefix canonical-term DAG.
func Compile(indexes [][]string) (*Plan, error) {
	bNodes := []trieBuildNode{{leafCol: -1}}
	var tokenArena []byte
	colCount := 0
	planIndexes := make([]planIndex, len(indexes))
	dagNodes := []dagNode{{parent: -1}}

	for idxID, specs := range indexes {
		if len(specs) == 0 || len(specs) > MaxIndexColumns {
			return nil, ErrInvalidSpec
		}
		var pi planIndex
		pi.arity = uint8(len(specs))
		parentDAG := int32(0)

		for ci, spec := range specs {
			toks, err := ParseRFC6901Tokens(spec)
			if err != nil {
				return nil, err
			}
			cur := int32(0)
			for _, tok := range toks {
				found := int32(-1)
				for _, e := range bNodes[cur].edges {
					if bytes.Equal(e.token, tok) {
						found = e.child
						break
					}
				}
				if found < 0 {
					child := int32(len(bNodes))
					bNodes = append(bNodes, trieBuildNode{leafCol: -1})
					bNodes[cur].edges = append(bNodes[cur].edges, trieBuildEdge{
						token:    tok,
						arrayIdx: parseCanonicalArrayIndex(tok),
						child:    child,
					})
					found = child
				}
				cur = found
			}
			leaf := bNodes[cur].leafCol
			if leaf < 0 {
				if colCount >= MaxCols {
					return nil, ErrTooManyCols
				}
				leaf = int8(colCount)
				bNodes[cur].leafCol = leaf
				colCount++
			}
			col := uint8(leaf)
			pi.cols[ci] = col
			pi.colMask |= uint64(1) << uint(col)

			// Intern shared-prefix DAG node (parentDAG, col).
			dagID := int32(-1)
			for d := 1; d < len(dagNodes); d++ {
				if dagNodes[d].parent == parentDAG && dagNodes[d].col == col {
					dagID = int32(d)
					break
				}
			}
			if dagID < 0 {
				dagID = int32(len(dagNodes))
				dagNodes = append(dagNodes, dagNode{parent: parentDAG, col: col})
			}
			pi.dagPath[ci] = dagID
			parentDAG = dagID
		}
		planIndexes[idxID] = pi
	}

	// Mark DAG nodes that are shared across prefixes or duplicate full indexes.
	// Unshared leaf DAG nodes materialize straight into termOut without copying
	// through dagBuf.
	dagNodes[0].shared = true
	for d := 1; d < len(dagNodes); d++ {
		if parent := dagNodes[d].parent; parent >= 0 {
			dagNodes[parent].shared = true
		}
	}
	termUses := make([]uint8, len(dagNodes))
	for i := range planIndexes {
		if n := planIndexes[i].arity; n > 0 {
			id := planIndexes[i].dagPath[n-1]
			if termUses[id] < 2 {
				termUses[id]++
				if termUses[id] >= 2 {
					dagNodes[id].shared = true
				}
			}
		}
	}

	// Flatten trie into contiguous pointer-free node, edge & lookup-hash slices.
	flatNodes := make([]trieNode, len(bNodes))
	totalEdges := 0
	for i := range bNodes {
		totalEdges += len(bNodes[i].edges)
	}
	flatEdges := make([]trieEdge, 0, totalEdges)
	var edgeHash []int32
	for i := range bNodes {
		start := uint32(len(flatEdges))
		var lenMask uint64
		for _, e := range bNodes[i].edges {
			lenMask |= tokLenBit(len(e.token))
			off := uint32(len(tokenArena))
			tokenArena = append(tokenArena, e.token...)
			flatEdges = append(flatEdges, trieEdge{
				tokOff:   off,
				tokLen:   uint32(len(e.token)),
				arrayIdx: e.arrayIdx,
				child:    e.child,
			})
		}
		var hashOff, hashMask uint32
		if n := len(bNodes[i].edges); n >= 4 {
			tblSize := 8
			for tblSize < n*2 {
				tblSize <<= 1
			}
			hashOff = uint32(len(edgeHash))
			hashMask = uint32(tblSize - 1)
			edgeHash = append(edgeHash, make([]int32, tblSize)...)
			for k, e := range bNodes[i].edges {
				slot := fnvHash(e.token) & hashMask
				for edgeHash[hashOff+slot] != 0 {
					slot = (slot + 1) & hashMask
				}
				edgeHash[hashOff+slot] = int32(start) + int32(k) + 1
			}
		}
		flatNodes[i] = trieNode{
			edgeStart: start,
			edgeCount: uint32(len(bNodes[i].edges)),
			hashOff:   hashOff,
			hashMask:  hashMask,
			lenMask:   lenMask,
			leafCol:   bNodes[i].leafCol,
		}
	}

	flatOnly := len(flatNodes) > 1
	for i := 1; i < len(flatNodes); i++ {
		if flatNodes[i].edgeCount != 0 || flatNodes[i].leafCol < 0 {
			flatOnly = false
			break
		}
	}

	return &Plan{
		colCount:   colCount,
		indexCount: len(indexes),
		flatOnly:   flatOnly,
		tokenArena: tokenArena,
		trieNodes:  flatNodes,
		trieEdges:  flatEdges,
		edgeHash:   edgeHash,
		dagNodes:   dagNodes,
		indexes:    planIndexes,
	}, nil
}

// ParseRFC6901Tokens parses an RFC 6901 JSON Pointer into unescaped token byte
// slices, failing closed on missing leading slash, invalid ~ escapes, or depth
// exceeding [MaxDepth].
func ParseRFC6901Tokens(spec string) ([][]byte, error) {
	if len(spec) < 1 || spec[0] != '/' {
		return nil, ErrInvalidSpec
	}
	rest := spec[1:]
	if len(rest) == 0 {
		// "/" designates the empty-string key "".
		return [][]byte{{}}, nil
	}
	var toks [][]byte
	for {
		slash := -1
		for i := range len(rest) {
			if rest[i] == '/' {
				slash = i
				break
			}
		}
		var raw string
		last := slash < 0
		if last {
			raw = rest
		} else {
			raw = rest[:slash]
			rest = rest[slash+1:]
		}
		if len(raw) > 0 && bytes.IndexByte([]byte(raw), '~') >= 0 {
			unesc := make([]byte, 0, len(raw))
			for i := 0; i < len(raw); i++ {
				if raw[i] != '~' {
					unesc = append(unesc, raw[i])
					continue
				}
				if i+1 >= len(raw) {
					return nil, ErrInvalidSpec
				}
				switch raw[i+1] {
				case '0':
					unesc = append(unesc, '~')
				case '1':
					unesc = append(unesc, '/')
				default:
					return nil, ErrInvalidSpec
				}
				i++
			}
			toks = append(toks, unesc)
		} else {
			toks = append(toks, []byte(raw))
		}
		if last {
			break
		}
	}
	if len(toks) > MaxDepth {
		return nil, ErrInvalidSpec
	}
	return toks, nil
}

func parseCanonicalArrayIndex(tok []byte) int32 {
	if len(tok) == 0 {
		return -1
	}
	if len(tok) == 1 && tok[0] == '0' {
		return 0
	}
	if tok[0] < '1' || tok[0] > '9' {
		return -1
	}
	for i := 1; i < len(tok); i++ {
		if tok[i] < '0' || tok[i] > '9' {
			return -1
		}
	}
	v, err := strconv.Atoi(string(tok))
	if err != nil || v < 0 || v > 1<<20 {
		return -1
	}
	return int32(v)
}
