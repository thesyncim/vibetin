package exacttrie

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sync"
	"testing"

	"github.com/thesyncim/vibetin/termleaf"
)

func refEncodeDocumentTerm(dst []byte, comps []termleaf.KeyComponent, specs []string, raw []byte) ([]byte, bool, error) {
	var parsed any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&parsed); err != nil {
		return nil, false, err
	}
	comps = comps[:0]
	for _, spec := range specs {
		toks, err := ParseRFC6901Tokens(spec)
		if err != nil {
			return nil, false, err
		}
		cur := parsed
		found := true
		for _, tok := range toks {
			switch node := cur.(type) {
			case map[string]any:
				v, ok := node[string(tok)]
				if !ok {
					found = false
				} else {
					cur = v
				}
			case []any:
				idx := parseCanonicalArrayIndex(tok)
				if idx < 0 || int(idx) >= len(node) {
					found = false
				} else {
					cur = node[idx]
				}
			default:
				found = false
			}
			if !found {
				break
			}
		}
		if !found {
			break
		}
		switch v := cur.(type) {
		case nil:
			comps = append(comps, termleaf.KeyComponent{Kind: termleaf.KindNull, Direction: termleaf.Ascending, JSON: []byte("null")})
		case bool:
			j := []byte("false")
			if v {
				j = []byte("true")
			}
			comps = append(comps, termleaf.KeyComponent{Kind: termleaf.KindBool, Direction: termleaf.Ascending, JSON: j})
		case json.Number:
			comps = append(comps, termleaf.KeyComponent{Kind: termleaf.KindNumber, Direction: termleaf.Ascending, JSON: []byte(v.String())})
		case string:
			quoted, err := json.Marshal(v)
			if err != nil {
				return nil, false, err
			}
			comps = append(comps, termleaf.KeyComponent{Kind: termleaf.KindString, Direction: termleaf.Ascending, JSON: quoted})
		default:
			// Non-scalar container truncates leading prefix.
			goto done
		}
	}
done:
	if len(comps) == 0 {
		return nil, false, nil
	}
	out, ok := termleaf.AppendKey(dst, comps)
	if !ok {
		return nil, false, ErrTermTooLarge
	}
	return out, true, nil
}

func makeTrieSpecs() [][]string {
	return [][]string{
		{"/a"},
		{"/a", "/b"},
		{"/a", "/b", "/c"},
		{"/a", "/b", "/meta/region"},
		{"/meta/region"},
		{"/meta/region", "/payload/user/tier"},
		{"/payload/user/tier"},
		{"/esc/a~1b"},
		{"/esc/c~0d"},
		{"/a", "/esc/a~1b", "/items/0"},
	}
}

func makeTrieDocs(n int) [][]byte {
	docs := make([][]byte, n)
	regions := []string{"us-east-1", "eu-central-1", "ap-south-1", "us-west-2"}
	tiers := []string{"free", "pro", "enterprise"}
	for i := range n {
		switch i % 6 {
		case 0:
			docs[i] = fmt.Appendf(nil,
				`{"a":%d,"b":"grp-%d","c":true,"noise":"ignored-payload-%d","meta":{"region":%q,"ver":1},"payload":{"user":{"tier":%q,"id":%d}},"esc":{"a/b":"slash-%d","c~d":%d},"items":[%d,%d]}`,
				i%17, i%5, i, regions[i%4], tiers[i%3], i*3, i%7, i*11, i*13, i+1)
		case 1:
			docs[i] = fmt.Appendf(nil,
				`{"a":%d,"b":"grp-%d","payload":{"user":{"tier":%q}},"esc":{"c~d":null},"items":[%d]}`,
				i%17, i%5, tiers[i%3], i*13)
		case 2:
			docs[i] = []byte(`{"a":1.0e2,"b":null,"c":false,"meta":{"region":null},"payload":{"user":{"tier":"pro"}},"esc":{"a/b":"x\\y","c~d":42},"items":[0]}`)
		case 3:
			docs[i] = fmt.Appendf(nil,
				`{"a":%d,"b":{"nested":1},"c":true,"meta":{"region":"us-east-1"},"items":[]}`, i%9)
		case 4:
			docs[i] = fmt.Appendf(nil,
				`{"a":%d,"b":"k","c":true,"meta":{"region":"eu-central-1"},"esc":{"a\/b":"escaped-%d","c\u007ed":9},"items":[7,8]}`,
				i%13, i)
		default:
			docs[i] = []byte(`{"other":1,"meta":{"region":"ap-south-1"},"payload":{"user":{"tier":"free"}}}`)
		}
	}
	return docs
}

func makeFlatCompositeSpecs(count int) [][]string {
	all := [][]string{
		{"/a"},
		{"/a", "/b"},
		{"/a", "/b", "/c"},
		{"/grp"},
		{"/grp", "/tag"},
		{"/a", "/grp"},
		{"/tag", "/c"},
		{"/a", "/tag"},
	}
	return all[:count]
}

func TestPlanParityAndEdgeCases(t *testing.T) {
	specs := makeTrieSpecs()
	plan, err := Compile(specs)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if plan.IndexCount() != len(specs) {
		t.Fatalf("IndexCount = %d, want %d", plan.IndexCount(), len(specs))
	}
	if plan.DAGNodeCount() >= 20 {
		t.Fatalf("expected shared-prefix DAG deduplication, got %d nodes", plan.DAGNodeCount())
	}
	if plan.IsFlatOnly() {
		t.Fatal("expected nested plan IsFlatOnly() == false")
	}

	docs := makeTrieDocs(256)
	var sc TermScratch
	var refComps [MaxIndexColumns]termleaf.KeyComponent
	var refKey [termleaf.MaxKeyBytes]byte

	// 1. Single-document byte-for-byte parity vs reference JSON decoder + termleaf.AppendKey.
	for di, raw := range docs {
		mask, err := plan.ExtractFieldsInto(raw, sc.ExtractScratch())
		if err != nil {
			t.Fatalf("doc %d ExtractFieldsInto: %v", di, err)
		}
		if mask != sc.ExtractScratch().PresentMask() {
			t.Fatalf("doc %d PresentMask mismatch", di)
		}
		sc.ResetForPlan(plan, mask)
		for idxID, spec := range specs {
			got, gotOK, err := plan.EncodeIndexTermInto(idxID, sc.ExtractScratch(), &sc)
			if err != nil {
				t.Fatalf("doc %d idx %d plan error: %v", di, idxID, err)
			}
			want, wantOK, refErr := refEncodeDocumentTerm(refKey[:0], refComps[:], spec, raw)
			if refErr != nil {
				t.Fatalf("doc %d idx %d ref error: %v", di, idxID, refErr)
			}
			if gotOK != wantOK || (wantOK && !bytes.Equal(got, want)) {
				t.Fatalf("doc %d idx %d parity mismatch: got (%v,%x) want (%v,%x) doc=%s",
					di, idxID, gotOK, got, wantOK, want, raw)
			}
			if gotOK && !termleaf.ValidKey(got) {
				t.Fatalf("doc %d idx %d emitted invalid termleaf key %x", di, idxID, got)
			}
		}
	}

	// 2. PlanMutationInto parity: INSERT, unchanged UPDATE, partial UPDATE, DELETE.
	type delta struct {
		idxID int
		term  []byte
		add   bool
	}
	runRef := func(oldRaw, newRaw []byte, found, deleting bool) []delta {
		var out []delta
		for idxID, spec := range specs {
			var ot, nt []byte
			var op, np bool
			if found {
				ot, op, err = refEncodeDocumentTerm(refKey[:0], refComps[:], spec, oldRaw)
				if err != nil {
					t.Fatal(err)
				}
				ot = bytes.Clone(ot)
			}
			if !deleting {
				nt, np, err = refEncodeDocumentTerm(refKey[:0], refComps[:], spec, newRaw)
				if err != nil {
					t.Fatal(err)
				}
				nt = bytes.Clone(nt)
			}
			if op && np && bytes.Equal(ot, nt) {
				continue
			}
			if op {
				out = append(out, delta{idxID, ot, false})
			}
			if np {
				out = append(out, delta{idxID, nt, true})
			}
		}
		return out
	}
	runPlan := func(oldRaw, newRaw []byte, found, deleting bool) ([]delta, int) {
		var out []delta
		eval, err := plan.PlanMutationInto(oldRaw, newRaw, found, deleting, &sc, func(idxID int, term []byte, add bool) error {
			out = append(out, delta{idxID, bytes.Clone(term), add})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return out, eval
	}
	assertDeltas := func(label string, got, want []delta) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s delta count mismatch: got %d want %d", label, len(got), len(want))
		}
		for i := range got {
			if got[i].idxID != want[i].idxID || got[i].add != want[i].add || !bytes.Equal(got[i].term, want[i].term) {
				t.Fatalf("%s delta %d mismatch: got %+v want %+v", label, i, got[i], want[i])
			}
		}
	}

	gotIns, _ := runPlan(nil, docs[0], false, false)
	assertDeltas("INSERT", gotIns, runRef(nil, docs[0], false, false))

	gotSame, evalSame := runPlan(docs[0], docs[0], true, false)
	if evalSame != 0 || len(gotSame) != 0 {
		t.Fatalf("unchanged UPDATE evaluated %d indexes / %d deltas, want 0/0", evalSame, len(gotSame))
	}

	oldDoc := docs[0]
	newDoc := bytes.Replace(oldDoc, []byte(`"us-east-1"`), []byte(`"ap-southeast-2"`), 1)
	gotPart, evalPart := runPlan(oldDoc, newDoc, true, false)
	if evalPart != 3 {
		t.Fatalf("partial /meta/region UPDATE evaluated %d indexes, want 3", evalPart)
	}
	assertDeltas("PARTIAL_UPDATE", gotPart, runRef(oldDoc, newDoc, true, false))

	gotDel, _ := runPlan(docs[0], nil, true, true)
	assertDeltas("DELETE", gotDel, runRef(docs[0], nil, true, true))

	// 3. 256-row leaf derivation parity.
	var gotLeaf, wantLeaf []delta
	if err := plan.DeriveLeafTermsInto(docs, &sc, func(_, idxID int, term []byte) error {
		gotLeaf = append(gotLeaf, delta{idxID, bytes.Clone(term), true})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, raw := range docs {
		for idxID, spec := range specs {
			term, ok, err := refEncodeDocumentTerm(refKey[:0], refComps[:], spec, raw)
			if err != nil {
				t.Fatal(err)
			}
			if ok {
				wantLeaf = append(wantLeaf, delta{idxID, bytes.Clone(term), true})
			}
		}
	}
	assertDeltas("LEAF_256", gotLeaf, wantLeaf)

	// 4. Special pointer / JSON edge cases: empty-string key "/", root array, surrogate escape.
	emptyKeyPlan, err := Compile([][]string{{"/"}})
	if err != nil {
		t.Fatalf("Compile empty key: %v", err)
	}
	var esc TermScratch
	m, err := emptyKeyPlan.ExtractFieldsInto([]byte(`{"":42,"other":1}`), esc.ExtractScratch())
	if err != nil || m != 1 || string(esc.ExtractScratch().RawValue(0)) != "42" {
		t.Fatalf("empty key extract = (%b, %v, %q)", m, err, esc.ExtractScratch().RawValue(0))
	}

	arrPlan, err := Compile([][]string{{"/0"}, {"/1/name"}})
	if err != nil {
		t.Fatalf("Compile array root: %v", err)
	}
	m, err = arrPlan.ExtractFieldsInto([]byte(`["hi",{"name":"ada"}]`), esc.ExtractScratch())
	if err != nil || m != 0b11 || string(esc.ExtractScratch().RawValue(0)) != `"hi"` || string(esc.ExtractScratch().RawValue(1)) != `"ada"` {
		t.Fatalf("array root extract = (%b, %v)", m, err)
	}

	surrPlan, err := Compile([][]string{{"/🚀"}})
	if err != nil {
		t.Fatalf("Compile emoji key: %v", err)
	}
	m, err = surrPlan.ExtractFieldsInto([]byte(`{"\uD83D\uDE80":7}`), esc.ExtractScratch())
	if err != nil || m != 1 || string(esc.ExtractScratch().RawValue(0)) != "7" {
		t.Fatalf("surrogate key extract = (%b, %v)", m, err)
	}

	// 5. Fail-closed validation checks.
	for _, bad := range []string{"no_slash", "/bad~2escape", "/trailing~"} {
		if _, err := ParseRFC6901Tokens(bad); !errors.Is(err, ErrInvalidSpec) {
			t.Fatalf("ParseRFC6901Tokens(%q) err = %v, want ErrInvalidSpec", bad, err)
		}
	}
	for _, bad := range [][]byte{
		[]byte(`{"a":1`),
		[]byte(`{"a":1} trailing`),
		[]byte(``),
		[]byte(`123 trailing`),
		[]byte(`{"\uD800":1}`),
		[]byte("{\"a\":\"bad\x01ctrl\"}"),
	} {
		if _, err := plan.ExtractFieldsInto(bad, esc.ExtractScratch()); !errors.Is(err, ErrMalformedJSON) {
			t.Fatalf("ExtractFieldsInto(%q) err = %v, want ErrMalformedJSON", bad, err)
		}
	}
	overSpecs := make([][]string, MaxCols+1)
	for i := range overSpecs {
		overSpecs[i] = []string{fmt.Sprintf("/col_%02d", i)}
	}
	if _, err := Compile(overSpecs); !errors.Is(err, ErrTooManyCols) {
		t.Fatalf("expected ErrTooManyCols, got %v", err)
	}
	if _, err := Compile([][]string{{}}); !errors.Is(err, ErrInvalidSpec) {
		t.Fatalf("expected ErrInvalidSpec for empty index spec, got %v", err)
	}
}

func TestTypedColumnsParityAndFailClosed(t *testing.T) {
	nestedPlan, err := Compile(makeTrieSpecs())
	if err != nil {
		t.Fatal(err)
	}
	var sc TermScratch
	if ok, err := nestedPlan.EncodeFromTypedColumnsInto(
		[]TypedColumn{{Name: "a", Kind: TypedInt64, I64: 1}}, &sc, nil,
	); ok || err != nil {
		t.Fatalf("nested EncodeFromTypedColumnsInto = (%v, %v), want (false, nil)", ok, err)
	}

	escStr := "a\"b\\c\n\t\r\b\f\x00café🚀"
	escJSON, _ := json.Marshal(escStr)
	cases := []struct {
		name string
		doc  string
		cols []TypedColumn
	}{
		{
			name: "full_mixed_types",
			doc:  fmt.Sprintf(`{"a":100,"b":"grp-1","c":true,"grp":42,"tag":%s}`, escJSON),
			cols: []TypedColumn{
				{Name: "a", Kind: TypedInt64, I64: 100},
				{Name: "b", Kind: TypedText, Text: "grp-1"},
				{Name: "c", Kind: TypedBool, Bool: true},
				{Name: "grp", Kind: TypedInt64, I64: 42},
				{Name: "tag", Kind: TypedText, Text: escStr},
			},
		},
		{
			name: "float_equiv_100",
			doc:  `{"a":1.0e2,"b":"","c":false,"grp":-1.25e-5,"tag":"bytes-val"}`,
			cols: []TypedColumn{
				{Name: "a", Kind: TypedFloat64, F64: 100.0},
				{Name: "b", Kind: TypedText, Text: ""},
				{Name: "c", Kind: TypedBool, Bool: false},
				{Name: "grp", Kind: TypedFloat64, F64: -1.25e-5},
				{Name: "tag", Kind: TypedBytes, Bytes: []byte("bytes-val")},
			},
		},
		{
			name: "int64_extremes_and_zero",
			doc:  fmt.Sprintf(`{"a":%d,"b":%d,"c":0,"grp":-0.0,"tag":null}`, int64(math.MinInt64), int64(math.MaxInt64)),
			cols: []TypedColumn{
				{Name: "a", Kind: TypedInt64, I64: math.MinInt64},
				{Name: "b", Kind: TypedInt64, I64: math.MaxInt64},
				{Name: "c", Kind: TypedInt64, I64: 0},
				{Name: "grp", Kind: TypedFloat64, F64: math.Copysign(0, -1)},
				{Name: "tag", Kind: TypedNull},
			},
		},
		{
			name: "missing_trailing_cols_and_unindexed",
			doc:  `{"a":7,"noise":"ignored","tag":"only-tag"}`,
			cols: []TypedColumn{
				{Name: "a", Kind: TypedInt64, I64: 7},
				{Name: "noise", Kind: TypedText, Text: "ignored"},
				{Name: "tag", Kind: TypedText, Text: "only-tag"},
			},
		},
		{
			name: "duplicate_col_last_wins",
			doc:  `{"a":1,"a":9,"b":"first","b":"second"}`,
			cols: []TypedColumn{
				{Name: "a", Kind: TypedInt64, I64: 1},
				{Name: "a", Kind: TypedInt64, I64: 9},
				{Name: "b", Kind: TypedText, Text: "first"},
				{Name: "b", Kind: TypedText, Text: "second"},
			},
		},
		{
			name: "null_and_pi_and_float_bounds",
			doc:  fmt.Sprintf(`{"a":null,"b":3.141592653589793,"c":true,"grp":%g,"tag":%g}`, math.MaxFloat64, math.SmallestNonzeroFloat64),
			cols: []TypedColumn{
				{Name: "a", Kind: TypedNull},
				{Name: "b", Kind: TypedFloat64, F64: math.Pi},
				{Name: "c", Kind: TypedBool, Bool: true},
				{Name: "grp", Kind: TypedFloat64, F64: math.MaxFloat64},
				{Name: "tag", Kind: TypedFloat64, F64: math.SmallestNonzeroFloat64},
			},
		},
	}

	var refComps [MaxIndexColumns]termleaf.KeyComponent
	var refKey [termleaf.MaxKeyBytes]byte
	for _, nIdx := range []int{1, 4, 8} {
		specs := makeFlatCompositeSpecs(nIdx)
		plan, err := Compile(specs)
		if err != nil {
			t.Fatal(err)
		}
		if !plan.IsFlatOnly() {
			t.Fatalf("idx=%d expected IsFlatOnly() == true", nIdx)
		}
		for _, tc := range cases {
			raw := []byte(tc.doc)
			got := make(map[int][]byte)
			ok, err := plan.EncodeFromTypedColumnsInto(tc.cols, &sc, func(indexID int, term []byte) error {
				got[indexID] = bytes.Clone(term)
				return nil
			})
			if !ok || err != nil {
				t.Fatalf("idx=%d case=%s EncodeFromTypedColumnsInto = (%v, %v)", nIdx, tc.name, ok, err)
			}
			mask, err := plan.ExtractFieldsInto(raw, sc.ExtractScratch())
			if err != nil {
				t.Fatalf("idx=%d case=%s ExtractFieldsInto: %v", nIdx, tc.name, err)
			}
			sc.ResetForPlan(plan, mask)
			for idxID, spec := range specs {
				trieTerm, trieOK, err := plan.EncodeIndexTermInto(idxID, sc.ExtractScratch(), &sc)
				if err != nil {
					t.Fatalf("idx=%d case=%s trie encode: %v", nIdx, tc.name, err)
				}
				refTerm, refOK, err := refEncodeDocumentTerm(refKey[:0], refComps[:], spec, raw)
				if err != nil {
					t.Fatalf("idx=%d case=%s ref encode: %v", nIdx, tc.name, err)
				}
				gotTerm, gotOK := got[idxID]
				if gotOK != trieOK || trieOK != refOK || (refOK && (!bytes.Equal(gotTerm, trieTerm) || !bytes.Equal(trieTerm, refTerm))) {
					t.Fatalf("idx=%d case=%s id=%d mismatch:\n  typed=(%v,%x)\n  trie =(%v,%x)\n  ref  =(%v,%x)",
						nIdx, tc.name, idxID, gotOK, gotTerm, trieOK, trieTerm, refOK, refTerm)
				}
			}

			// Verify PlanMutationInto pending typed bypass matches JSON INSERT.
			mutTyped := make(map[int][]byte)
			mutJSON := make(map[int][]byte)
			sc.SetPendingTyped(tc.cols)
			_, err = plan.PlanMutationInto(nil, raw, false, false, &sc, func(idxID int, term []byte, add bool) error {
				if !add {
					t.Fatal("unexpected delete on insert")
				}
				mutTyped[idxID] = bytes.Clone(term)
				return nil
			})
			sc.ClearPendingTyped()
			if err != nil {
				t.Fatalf("idx=%d case=%s mut typed: %v", nIdx, tc.name, err)
			}
			_, err = plan.PlanMutationInto(nil, raw, false, false, &sc, func(idxID int, term []byte, _ bool) error {
				mutJSON[idxID] = bytes.Clone(term)
				return nil
			})
			if err != nil {
				t.Fatalf("idx=%d case=%s mut json: %v", nIdx, tc.name, err)
			}
			if len(mutTyped) != len(mutJSON) {
				t.Fatalf("idx=%d case=%s mut count mismatch: typed=%d json=%d", nIdx, tc.name, len(mutTyped), len(mutJSON))
			}
			for id, want := range mutJSON {
				if !bytes.Equal(mutTyped[id], want) {
					t.Fatalf("idx=%d case=%s id=%d mut mismatch: got=%x want=%x", nIdx, tc.name, id, mutTyped[id], want)
				}
			}
		}

		// Fail-closed cases on flat plan.
		for _, bad := range [][]TypedColumn{
			{{Name: "a", Kind: TypedFloat64, F64: math.NaN()}},
			{{Name: "a", Kind: TypedFloat64, F64: math.Inf(1)}},
			{{Name: "a", Kind: TypedFloat64, F64: math.Inf(-1)}},
			{{Name: "a", Kind: TypedText, Text: string([]byte{0xff, 0xfe})}},
			{{Name: "a", Kind: TypedBytes, Bytes: []byte{0xc3, 0x28}}},
			{{Name: "a", Kind: TypedKind(99)}},
		} {
			if ok, err := plan.EncodeFromTypedColumnsInto(bad, &sc, nil); ok || err != nil {
				t.Fatalf("expected fail-closed (false, nil) for %+v, got (%v, %v)", bad, ok, err)
			}
		}
	}
}

func TestZeroAllocsWarm(t *testing.T) {
	plan, err := Compile(makeTrieSpecs())
	if err != nil {
		t.Fatal(err)
	}
	docs := makeTrieDocs(256)
	oldDoc := docs[0]
	partDoc := bytes.Replace(oldDoc, []byte(`"us-east-1"`), []byte(`"ap-southeast-2"`), 1)
	var sc TermScratch
	emitNoOp := func(int, []byte, bool) error { return nil }
	emitLeafNoOp := func(int, int, []byte) error { return nil }

	for _, tc := range []struct {
		name string
		fn   func()
	}{
		{"ExtractFieldsInto", func() { _, _ = plan.ExtractFieldsInto(oldDoc, sc.ExtractScratch()) }},
		{"PlanMutation_INSERT", func() { _, _ = plan.PlanMutationInto(nil, oldDoc, false, false, &sc, emitNoOp) }},
		{"PlanMutation_Unchanged", func() { _, _ = plan.PlanMutationInto(oldDoc, oldDoc, true, false, &sc, emitNoOp) }},
		{"PlanMutation_Partial", func() { _, _ = plan.PlanMutationInto(oldDoc, partDoc, true, false, &sc, emitNoOp) }},
		{"DeriveLeaf_256", func() { _ = plan.DeriveLeafTermsInto(docs, &sc, emitLeafNoOp) }},
	} {
		for range 5 {
			tc.fn()
		}
		if allocs := testing.AllocsPerRun(50, tc.fn); allocs != 0 {
			t.Fatalf("%s warm allocs = %.2f, want 0.00", tc.name, allocs)
		}
	}

	flatPlan, err := Compile(makeFlatCompositeSpecs(8))
	if err != nil {
		t.Fatal(err)
	}
	cols := []TypedColumn{
		{Name: "a", Kind: TypedInt64, I64: 10042},
		{Name: "b", Kind: TypedText, Text: "group-alpha"},
		{Name: "c", Kind: TypedBool, Bool: true},
		{Name: "grp", Kind: TypedInt64, I64: 7},
		{Name: "tag", Kind: TypedText, Text: "distributed-consensus"},
	}
	emitTyped := func(int, []byte) error { return nil }
	for range 5 {
		if ok, err := flatPlan.EncodeFromTypedColumnsInto(cols, &sc, emitTyped); !ok || err != nil {
			t.Fatalf("warmup typed: ok=%v err=%v", ok, err)
		}
	}
	if allocs := testing.AllocsPerRun(200, func() {
		if ok, err := flatPlan.EncodeFromTypedColumnsInto(cols, &sc, emitTyped); !ok || err != nil {
			t.Fatalf("run typed: ok=%v err=%v", ok, err)
		}
	}); allocs != 0 {
		t.Fatalf("EncodeFromTypedColumnsInto warm allocs = %.2f, want 0.00", allocs)
	}
}

func TestPlanConcurrentReadOnly(t *testing.T) {
	plan, err := Compile(makeTrieSpecs())
	if err != nil {
		t.Fatal(err)
	}
	docs := makeTrieDocs(64)
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			var sc TermScratch
			for i := range 200 {
				doc := docs[(id*17+i)%len(docs)]
				_, err := plan.PlanMutationInto(nil, doc, false, false, &sc, func(_ int, term []byte, _ bool) error {
					if !termleaf.ValidKey(term) {
						return fmt.Errorf("invalid key emitted")
					}
					return nil
				})
				if err != nil {
					t.Errorf("goroutine %d iter %d: %v", id, i, err)
					return
				}
			}
		}(g)
	}
	wg.Wait()
}

func BenchmarkPlanTrieDAG(b *testing.B) {
	plan, err := Compile(makeTrieSpecs())
	if err != nil {
		b.Fatal(err)
	}
	docs := makeTrieDocs(256)
	oldDoc := docs[0]
	partDoc := bytes.Replace(oldDoc, []byte(`"us-east-1"`), []byte(`"ap-southeast-2"`), 1)
	var sc TermScratch
	emitNoOp := func(int, []byte, bool) error { return nil }
	emitLeafNoOp := func(int, int, []byte) error { return nil }

	b.Run("INSERT", func(b *testing.B) {
		_, _ = plan.PlanMutationInto(nil, oldDoc, false, false, &sc, emitNoOp)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			_, _ = plan.PlanMutationInto(nil, oldDoc, false, false, &sc, emitNoOp)
		}
	})
	b.Run("PartialUPDATE", func(b *testing.B) {
		_, _ = plan.PlanMutationInto(oldDoc, partDoc, true, false, &sc, emitNoOp)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			_, _ = plan.PlanMutationInto(oldDoc, partDoc, true, false, &sc, emitNoOp)
		}
	})
	b.Run("UnchangedUPDATE", func(b *testing.B) {
		_, _ = plan.PlanMutationInto(oldDoc, oldDoc, true, false, &sc, emitNoOp)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			_, _ = plan.PlanMutationInto(oldDoc, oldDoc, true, false, &sc, emitNoOp)
		}
	})
	b.Run("DeriveLeaf256", func(b *testing.B) {
		_ = plan.DeriveLeafTermsInto(docs, &sc, emitLeafNoOp)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			_ = plan.DeriveLeafTermsInto(docs, &sc, emitLeafNoOp)
		}
	})

	flatPlan, err := Compile(makeFlatCompositeSpecs(8))
	if err != nil {
		b.Fatal(err)
	}
	cols := []TypedColumn{
		{Name: "a", Kind: TypedInt64, I64: 10042},
		{Name: "b", Kind: TypedText, Text: "group-alpha"},
		{Name: "c", Kind: TypedBool, Bool: true},
		{Name: "grp", Kind: TypedInt64, I64: 7},
		{Name: "tag", Kind: TypedText, Text: "distributed-consensus"},
	}
	emitTyped := func(int, []byte) error { return nil }
	b.Run("TypedDAG_8Indexes", func(b *testing.B) {
		_, _ = flatPlan.EncodeFromTypedColumnsInto(cols, &sc, emitTyped)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			_, _ = flatPlan.EncodeFromTypedColumnsInto(cols, &sc, emitTyped)
		}
	})
}

func TestExtractArrayTrailingCommaAndStrictNumbers(t *testing.T) {
	plan, err := Compile([][]string{
		{"/1"},
		{"/a"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var sc ExtractScratch

	for _, bad := range []string{
		`[`,
		`[1,`,
		`[1,   `,
		`-`,
		`-.1`,
		`01`,
		`-01`,
		`1.`,
		`1.e2`,
		`1e`,
		`1e+`,
		`1e-`,
		`1.2.3`,
		`1-2`,
		`1e2e3`,
		`1..2--e++3`,
		`{"a":01}`,
		`{"a":1.}`,
		`{"a":1e+}`,
		`[1e]`,
		`{"x":-}`,
	} {
		if _, err := plan.ExtractFieldsInto([]byte(bad), &sc); !errors.Is(err, ErrMalformedJSON) {
			t.Errorf("ExtractFieldsInto(%q) err = %v, want ErrMalformedJSON", bad, err)
		}
	}

	for _, good := range []string{
		`0`,
		`-0`,
		`42`,
		`-1.25e+3`,
		`1e0`,
		`1E-05`,
		`0.5`,
		`{"a":1E+02,"b":[0,-0,1.25e-4]}`,
	} {
		if _, err := plan.ExtractFieldsInto([]byte(good), &sc); err != nil {
			t.Errorf("ExtractFieldsInto(%q) unexpected err: %v", good, err)
		}
	}
}
