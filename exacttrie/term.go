package exacttrie

import (
	"bytes"
	"math"
	"math/bits"
	"strconv"

	"github.com/thesyncim/vibekit/orderedkey"
	"github.com/thesyncim/vibetin/termleaf"
)

// TermScratch holds reusable memoization arenas for shared-prefix DAG canonical
// term encoding (0 B/op, 0 allocs/op warm). Each goroutine owns its own
// TermScratch.
type TermScratch struct {
	compBuf            []byte
	compOff            [MaxCols]int32
	compLen            [MaxCols]int32
	compValidMask      uint64
	compBadMask        uint64
	compErrMask        uint64
	dagBuf             []byte
	dagOff             []int32
	dagLen             []int32
	dagState           []uint8 // used only when len(dagNodes) > 64
	dagValidMask       uint64  // used when len(dagNodes) <= 64
	dagOverMask        uint64  // used when len(dagNodes) <= 64
	termOut            [termleaf.MaxKeyBytes]byte
	dagStack           [MaxIndexColumns]int32
	extractSc          ExtractScratch
	oldExtractSc       ExtractScratch
	newExtractSc       ExtractScratch
	oldTermSc          *TermScratch
	newTermSc          *TermScratch
	pendingTyped       []TypedColumn
	pendingTypedActive bool
}

// ExtractScratch returns the embedded scratch buffer for single-document extraction.
func (ts *TermScratch) ExtractScratch() *ExtractScratch {
	return &ts.extractSc
}

// SetPendingTyped configures pre-extracted flat columns to bypass JSON parsing
// on the new-row side of [Plan.PlanMutationInto] for flat-only plans.
func (ts *TermScratch) SetPendingTyped(cols []TypedColumn) {
	ts.pendingTyped = cols
	ts.pendingTypedActive = true
}

// ClearPendingTyped clears any pending typed columns previously set by
// [TermScratch.SetPendingTyped].
func (ts *TermScratch) ClearPendingTyped() {
	ts.pendingTyped = nil
	ts.pendingTypedActive = false
}

// ResetForPlan prepares ts's component and DAG memoization arenas for encoding
// a document whose extracted column presence bitmask is presentMask.
func (ts *TermScratch) ResetForPlan(p *Plan, presentMask uint64) {
	ts.compBuf = ts.compBuf[:0]
	ts.compValidMask = 0
	ts.compErrMask = 0
	ts.compBadMask = ^presentMask
	nDAG := len(p.dagNodes)
	if cap(ts.dagOff) < nDAG {
		ts.dagOff = make([]int32, nDAG)
		ts.dagLen = make([]int32, nDAG)
	} else {
		ts.dagOff = ts.dagOff[:nDAG]
		ts.dagLen = ts.dagLen[:nDAG]
	}
	if nDAG <= 64 {
		ts.dagValidMask = 1
		ts.dagOverMask = 0
	} else {
		if cap(ts.dagState) < nDAG {
			ts.dagState = make([]uint8, nDAG)
		} else {
			ts.dagState = ts.dagState[:nDAG]
		}
		clear(ts.dagState)
		ts.dagState[0] = 1
	}
	// Root DAG node 0 holds the single version byte.
	if cap(ts.dagBuf) < 1 {
		ts.dagBuf = make([]byte, 1, 64)
	} else {
		ts.dagBuf = ts.dagBuf[:1]
	}
	ts.dagBuf[0] = termVersion
	ts.dagOff[0] = 0
	ts.dagLen[0] = 1
}

func (ts *TermScratch) dagGetState(id int32, small bool) uint8 {
	if small {
		bit := uint64(1) << uint(id)
		if ts.dagValidMask&bit != 0 {
			return 1
		}
		if ts.dagOverMask&bit != 0 {
			return 2
		}
		return 0
	}
	return ts.dagState[id]
}

func (ts *TermScratch) dagSetValid(id int32, small bool) {
	if small {
		ts.dagValidMask |= uint64(1) << uint(id)
	} else {
		ts.dagState[id] = 1
	}
}

func (ts *TermScratch) dagSetOver(id int32, small bool) {
	if small {
		ts.dagOverMask |= uint64(1) << uint(id)
	} else {
		ts.dagState[id] = 2
	}
}

func (ts *TermScratch) encodeComponent(col int, raw []byte) bool {
	bit := uint64(1) << uint(col)
	if ts.compValidMask&bit != 0 {
		return true
	}
	if (ts.compBadMask|ts.compErrMask)&bit != 0 {
		return false
	}
	if len(raw) == 0 {
		ts.compBadMask |= bit
		return false
	}
	start := len(ts.compBuf)
	var encOK bool
	switch raw[0] {
	case '{', '[':
		ts.compBadMask |= bit
		return false
	case 'n':
		if bytes.Equal(raw, []byte("null")) {
			ts.compBuf, encOK = orderedkey.AppendNull(ts.compBuf, orderedkey.Ascending)
		}
	case 'f':
		if bytes.Equal(raw, []byte("false")) {
			ts.compBuf, encOK = orderedkey.AppendBool(ts.compBuf, false, orderedkey.Ascending)
		}
	case 't':
		if bytes.Equal(raw, []byte("true")) {
			ts.compBuf, encOK = orderedkey.AppendBool(ts.compBuf, true, orderedkey.Ascending)
		}
	case '"':
		ts.compBuf, encOK = orderedkey.AppendJSONString(ts.compBuf, raw, orderedkey.Ascending)
	default:
		ts.compBuf, encOK = orderedkey.AppendNumber(ts.compBuf, raw, orderedkey.Ascending)
	}
	if !encOK || len(ts.compBuf)-start >= termleaf.MaxKeyBytes {
		ts.compBuf = ts.compBuf[:start]
		ts.compErrMask |= bit
		return false
	}
	ts.compOff[col] = int32(start)
	ts.compLen[col] = int32(len(ts.compBuf) - start)
	ts.compValidMask |= bit
	return true
}

func (p *Plan) materializeDAGTerm(dagID int32, ts *TermScratch) ([]byte, bool, error) {
	node := &p.dagNodes[dagID]
	// Fast path for unshared terminal DAG nodes: write directly into termOut
	// without allocating, appending, or reading back through dagBuf.
	if !node.shared {
		if node.parent == 0 {
			cOff := ts.compOff[node.col]
			cLen := ts.compLen[node.col]
			newLen := 1 + int(cLen)
			if newLen >= termleaf.MaxKeyBytes {
				return nil, false, ErrTermTooLarge
			}
			ts.termOut[0] = termVersion
			copy(ts.termOut[1:], ts.compBuf[cOff:cOff+cLen])
			ts.termOut[newLen] = termTerminator
			return ts.termOut[:newLen+1], true, nil
		}
		if err := p.ensureDAGNode(node.parent, ts); err != nil {
			return nil, false, err
		}
		pOff := ts.dagOff[node.parent]
		pLen := ts.dagLen[node.parent]
		cOff := ts.compOff[node.col]
		cLen := ts.compLen[node.col]
		newLen := int(pLen) + int(cLen)
		if newLen >= termleaf.MaxKeyBytes {
			return nil, false, ErrTermTooLarge
		}
		copy(ts.termOut[:pLen], ts.dagBuf[pOff:pOff+pLen])
		copy(ts.termOut[pLen:], ts.compBuf[cOff:cOff+cLen])
		ts.termOut[newLen] = termTerminator
		return ts.termOut[:newLen+1], true, nil
	}
	if err := p.ensureDAGNode(dagID, ts); err != nil {
		return nil, false, err
	}
	off := ts.dagOff[dagID]
	ln := ts.dagLen[dagID]
	copy(ts.termOut[:ln], ts.dagBuf[off:off+ln])
	ts.termOut[ln] = termTerminator
	return ts.termOut[:ln+1], true, nil
}

func (p *Plan) ensureDAGNode(dagID int32, ts *TermScratch) error {
	small := len(p.dagNodes) <= 64
	switch ts.dagGetState(dagID, small) {
	case 1:
		return nil
	case 2:
		return ErrTermTooLarge
	}
	// Push uncomputed ancestors onto fixed stack (depth <= MaxIndexColumns).
	top := 0
	cur := dagID
	for ts.dagGetState(cur, small) == 0 {
		ts.dagStack[top] = cur
		top++
		cur = p.dagNodes[cur].parent
	}
	if ts.dagGetState(cur, small) == 2 {
		ts.dagSetOver(dagID, small)
		return ErrTermTooLarge
	}
	for i := top - 1; i >= 0; i-- {
		id := ts.dagStack[i]
		n := p.dagNodes[id]
		pOff := ts.dagOff[n.parent]
		pLen := ts.dagLen[n.parent]
		cOff := ts.compOff[n.col]
		cLen := ts.compLen[n.col]
		newLen := int(pLen) + int(cLen)
		// Body length (version byte + components) must stay < MaxKeyBytes so
		// appending the 1-byte terminator stays <= termleaf.MaxKeyBytes.
		if newLen >= termleaf.MaxKeyBytes {
			ts.dagSetOver(id, small)
			return ErrTermTooLarge
		}
		outStart := len(ts.dagBuf)
		if cap(ts.dagBuf)-outStart < newLen {
			grown := make([]byte, outStart+max(newLen, cap(ts.dagBuf)))
			copy(grown, ts.dagBuf)
			ts.dagBuf = grown[:outStart]
		}
		ts.dagBuf = ts.dagBuf[:outStart+newLen]
		copy(ts.dagBuf[outStart:], ts.dagBuf[pOff:pOff+pLen])
		copy(ts.dagBuf[outStart+int(pLen):], ts.compBuf[cOff:cOff+cLen])
		ts.dagOff[id] = int32(outStart)
		ts.dagLen[id] = int32(newLen)
		ts.dagSetValid(id, small)
	}
	return nil
}

// EncodeIndexTermInto encodes the canonical exact-index term for indexID from
// an already-extracted [ExtractScratch] using component memoization and the
// shared-prefix DAG. Returned slices borrow ts and are overwritten by the next
// call. Allocates 0 B/op, 0 allocs/op warm.
func (p *Plan) EncodeIndexTermInto(
	indexID int,
	ex *ExtractScratch,
	ts *TermScratch,
) ([]byte, bool, error) {
	pi := &p.indexes[indexID]
	n := 0
	for ci := 0; ci < int(pi.arity); ci++ {
		col := int(pi.cols[ci])
		if !ts.encodeComponent(col, ex.vals[col]) {
			if ts.compErrMask&(uint64(1)<<uint(col)) != 0 {
				return nil, false, ErrTermTooLarge
			}
			break
		}
		n = ci + 1
	}
	if n == 0 {
		return nil, false, nil
	}
	return p.materializeDAGTerm(pi.dagPath[n-1], ts)
}

func (p *Plan) prepareTypedComponentsInto(
	cols []TypedColumn,
	ts *TermScratch,
) (presentMask uint64, ok bool) {
	if p == nil || ts == nil || !p.flatOnly {
		return 0, false
	}
	var lastIdx [MaxCols]int32
	var seenMask uint64
	for i := range cols {
		colID, found := p.TopLevelColID(cols[i].Name)
		if !found {
			continue
		}
		bit := uint64(1) << uint(colID)
		seenMask |= bit
		lastIdx[colID] = int32(i)
	}
	ts.ResetForPlan(p, seenMask)
	var numBuf [64]byte
	for mask := seenMask; mask != 0; {
		colID := bits.TrailingZeros64(mask)
		mask &= mask - 1
		c := &cols[lastIdx[colID]]
		start := len(ts.compBuf)
		var encOK bool
		switch c.Kind {
		case TypedNull:
			ts.compBuf, encOK = orderedkey.AppendNull(ts.compBuf, orderedkey.Ascending)
		case TypedBool:
			ts.compBuf, encOK = orderedkey.AppendBool(ts.compBuf, c.Bool, orderedkey.Ascending)
		case TypedInt64:
			ts.compBuf = orderedkey.AppendInt64Ascending(ts.compBuf, c.I64)
			encOK = true
		case TypedFloat64:
			if math.IsNaN(c.F64) || math.IsInf(c.F64, 0) {
				ts.compBuf = ts.compBuf[:start]
				return 0, false
			}
			numBytes := strconv.AppendFloat(numBuf[:0], c.F64, 'g', -1, 64)
			ts.compBuf, encOK = orderedkey.AppendNumber(ts.compBuf, numBytes, orderedkey.Ascending)
		case TypedText:
			ts.compBuf, encOK = orderedkey.AppendStringString(ts.compBuf, c.Text, orderedkey.Ascending)
		case TypedBytes:
			ts.compBuf, encOK = orderedkey.AppendString(ts.compBuf, c.Bytes, orderedkey.Ascending)
		default:
			ts.compBuf = ts.compBuf[:start]
			return 0, false
		}
		if !encOK {
			ts.compBuf = ts.compBuf[:start]
			return 0, false
		}
		compLen := len(ts.compBuf) - start
		bit := uint64(1) << uint(colID)
		if compLen >= termleaf.MaxKeyBytes {
			ts.compBuf = ts.compBuf[:start]
			ts.compErrMask |= bit
			continue
		}
		ts.compOff[colID] = int32(start)
		ts.compLen[colID] = int32(compLen)
		ts.compValidMask |= bit
	}
	return seenMask, true
}

func (p *Plan) encodePreloadedIndexTermInto(
	indexID int,
	ts *TermScratch,
) ([]byte, bool, error) {
	pi := &p.indexes[indexID]
	n := 0
	for ci := 0; ci < int(pi.arity); ci++ {
		col := int(pi.cols[ci])
		bit := uint64(1) << uint(col)
		if ts.compValidMask&bit != 0 {
			n = ci + 1
			continue
		}
		if ts.compErrMask&bit != 0 {
			return nil, false, ErrTermTooLarge
		}
		break
	}
	if n == 0 {
		return nil, false, nil
	}
	return p.materializeDAGTerm(pi.dagPath[n-1], ts)
}

// EncodeFromTypedColumnsInto encodes canonical exact-index terms for all
// indexes directly from pre-extracted flat scalar column values through the
// shared-prefix DAG — zero JSON parsing and 0 B/op, 0 allocs/op warm.
//
// Returns ok=false (fail closed) if p is nil, contains any nested JSON path
// (!p.IsFlatOnly()), or encounters an unsupported column kind, NaN/Inf, or
// invalid UTF-8. Borrowed term slices passed to emit are only valid until the
// next index iteration.
func (p *Plan) EncodeFromTypedColumnsInto(
	cols []TypedColumn,
	sc *TermScratch,
	emit func(indexID int, term []byte) error,
) (ok bool, err error) {
	if p == nil || sc == nil || !p.flatOnly {
		return false, nil
	}
	if _, ok = p.prepareTypedComponentsInto(cols, sc); !ok {
		return false, nil
	}
	for indexID := range p.indexes {
		term, present, encErr := p.encodePreloadedIndexTermInto(indexID, sc)
		if encErr != nil {
			return true, encErr
		}
		if present && emit != nil {
			if emitErr := emit(indexID, term); emitErr != nil {
				return true, emitErr
			}
		}
	}
	return true, nil
}

// PlanMutationInto extracts oldRaw and newRaw in at most one trie pass each,
// skips untouched indexes with a single (changedMask & idx.colMask) == 0 check,
// and emits canonical (indexID, term, add) deltas using shared-prefix DAG
// memoization. When pending typed columns are set on sc for a flat-only plan,
// new-row JSON extraction is bypassed. Returns the number of indexes evaluated.
// Allocates 0 B/op warm.
func (p *Plan) PlanMutationInto(
	oldRaw, newRaw []byte,
	found, deleting bool,
	sc *TermScratch,
	emit func(indexID int, term []byte, add bool) error,
) (evaluated int, err error) {
	if sc.oldTermSc == nil {
		sc.oldTermSc = &TermScratch{}
	}
	if sc.newTermSc == nil {
		sc.newTermSc = &TermScratch{}
	}
	var oldMask, newMask uint64
	if found {
		oldMask, err = p.ExtractFieldsInto(oldRaw, &sc.oldExtractSc)
		if err != nil {
			return 0, err
		}
	}
	newTyped := false
	if !deleting {
		if sc.pendingTypedActive && p.flatOnly {
			if _, ok := p.prepareTypedComponentsInto(sc.pendingTyped, sc.newTermSc); ok {
				newTyped = true
			}
		}
		if !newTyped {
			newMask, err = p.ExtractFieldsInto(newRaw, &sc.newExtractSc)
			if err != nil {
				return 0, err
			}
		}
	}

	var changedMask uint64
	if found && !deleting && !newTyped {
		changedMask = p.ComputeChangedMask(&sc.oldExtractSc, &sc.newExtractSc)
		if changedMask == 0 {
			return 0, nil
		}
	} else {
		changedMask = ^uint64(0)
	}

	if found {
		sc.oldTermSc.ResetForPlan(p, oldMask)
	}
	if !deleting && !newTyped {
		sc.newTermSc.ResetForPlan(p, newMask)
	}

	for indexID := range p.indexes {
		if (changedMask & p.indexes[indexID].colMask) == 0 {
			continue
		}
		evaluated++
		var oldTerm, newTerm []byte
		var oldPresent, newPresent bool
		if found {
			oldTerm, oldPresent, err = p.EncodeIndexTermInto(indexID, &sc.oldExtractSc, sc.oldTermSc)
			if err != nil {
				return evaluated, err
			}
		}
		if !deleting {
			if newTyped {
				newTerm, newPresent, err = p.encodePreloadedIndexTermInto(indexID, sc.newTermSc)
			} else {
				newTerm, newPresent, err = p.EncodeIndexTermInto(indexID, &sc.newExtractSc, sc.newTermSc)
			}
			if err != nil {
				return evaluated, err
			}
		}
		if oldPresent && newPresent && bytes.Equal(oldTerm, newTerm) {
			continue
		}
		if oldPresent {
			if err := emit(indexID, oldTerm, false); err != nil {
				return evaluated, err
			}
		}
		if newPresent {
			if err := emit(indexID, newTerm, true); err != nil {
				return evaluated, err
			}
		}
	}
	return evaluated, nil
}

// DeriveLeafTermsInto extracts and encodes canonical exact-index terms for all
// rows in a leaf batch using one trie pass and shared-prefix DAG memoization
// per row. Allocates 0 B/op, 0 allocs/op warm.
func (p *Plan) DeriveLeafTermsInto(
	docs [][]byte,
	sc *TermScratch,
	emit func(rowIdx, indexID int, term []byte) error,
) error {
	for rowIdx, raw := range docs {
		mask, err := p.ExtractFieldsInto(raw, &sc.extractSc)
		if err != nil {
			return err
		}
		sc.ResetForPlan(p, mask)
		for indexID := range p.indexes {
			term, present, err := p.EncodeIndexTermInto(indexID, &sc.extractSc, sc)
			if err != nil {
				return err
			}
			if present {
				if err := emit(rowIdx, indexID, term); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
