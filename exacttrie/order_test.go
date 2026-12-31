package exacttrie

import (
	"bytes"
	"errors"
	"fmt"
	"math/bits"
	"testing"

	"github.com/thesyncim/vibetin/termleaf"
)

func mustTermKey(tb testing.TB, comps ...termleaf.KeyComponent) []byte {
	tb.Helper()
	key, ok := termleaf.AppendKey(nil, comps)
	if !ok {
		tb.Fatalf("termleaf.AppendKey failed for %+v", comps)
	}
	return key
}

func strComp(s string) termleaf.KeyComponent {
	return termleaf.KeyComponent{Kind: termleaf.KindString, Direction: termleaf.Ascending, JSON: fmt.Appendf(nil, "%q", s)}
}

func nullComp() termleaf.KeyComponent {
	return termleaf.KeyComponent{Kind: termleaf.KindNull, Direction: termleaf.Ascending, JSON: []byte("null")}
}

func intComp(v int) termleaf.KeyComponent {
	return termleaf.KeyComponent{Kind: termleaf.KindNumber, Direction: termleaf.Ascending, JSON: fmt.Appendf(nil, "%d", v)}
}

func TestBucketScratchAndWalk(t *testing.T) {
	var sc BucketScratch
	kAlpha := mustTermKey(t, strComp("alpha"))
	kBeta := mustTermKey(t, strComp("beta"))

	if !sc.Add(kBeta, 130) || !sc.Add(kAlpha, 1) || !sc.Add(kAlpha, 65) || !sc.Add(kAlpha, 2) || !sc.Add(kAlpha, 1) {
		t.Fatal("Add failed unexpectedly")
	}
	if sc.Add(make([]byte, 70000), 0) {
		t.Fatal("expected Add to reject key > uint16")
	}
	postings, keys := sc.Build()
	b := Bucket{ID: 7, Postings: postings, Keys: keys}

	if got := b.TermRows(kAlpha); got != 3 {
		t.Fatalf("TermRows(alpha) = %d, want 3", got)
	}
	if got := b.TermRows(kBeta); got != 1 {
		t.Fatalf("TermRows(beta) = %d, want 1", got)
	}
	if got := b.TermRows(mustTermKey(t, strComp("missing"))); got != 0 {
		t.Fatalf("TermRows(missing) = %d, want 0", got)
	}

	var seen []string
	var rows []int
	for w := b.Walk(); w.Next(); {
		seen = append(seen, string(w.Key()))
		rows = append(rows, w.Rows())
		if bytes.Equal(w.Key(), kAlpha) {
			m := w.Masks()
			if m[0] != (1<<1)|(1<<2) || m[1] != (1<<1) || m[2] != 0 || m[3] != 0 {
				t.Fatalf("unexpected alpha masks: %#x", m)
			}
		}
	}
	if len(seen) != 2 || seen[0] != string(kAlpha) || seen[1] != string(kBeta) || rows[0] != 3 || rows[1] != 1 {
		t.Fatalf("walk mismatch: seen=%d rows=%v", len(seen), rows)
	}
}

func TestOrderBucketsEachRunAndTermleafCut(t *testing.T) {
	const (
		numBuckets = 8
		rowsPerBkt = 2048 // > DefaultRangePostings total so multi-range partitioning runs
	)
	var sc BucketScratch
	buckets := make([]Bucket, numBuckets)
	wantRows := make(map[string]int)
	live := make(map[uint32]*[termleaf.TileChunks]uint64)

	for bid := range numBuckets {
		sc.Reset()
		for r := range rowsPerBkt {
			k := mustTermKey(t, strComp(fmt.Sprintf("tenant-%03d", (bid*31+r)%700)))
			slot := uint8(r % 256)
			if !sc.Add(k, slot) {
				t.Fatalf("Add failed at bid=%d r=%d", bid, r)
			}
			live[uint32(bid)<<2|uint32(slot>>6)] = &[termleaf.TileChunks]uint64{0: ^uint64(0)}
		}
		postings, keys := sc.Build()
		b := Bucket{ID: uint32(bid), Postings: postings, Keys: keys}
		for w := b.Walk(); w.Next(); {
			wantRows[string(w.Key())] += w.Rows()
		}
		buckets[bid] = b
	}

	// Shuffle input order to confirm deterministic ID sorting.
	buckets[0], buckets[numBuckets-1] = buckets[numBuckets-1], buckets[0]

	order, err := OrderBucketsWithWorkers(buckets, 4)
	if err != nil {
		t.Fatalf("OrderBucketsWithWorkers: %v", err)
	}
	if len(order.Ranges) < 2 {
		t.Fatalf("expected multi-range split, got %d range(s)", len(order.Ranges))
	}

	// Verify strict global ordering across all ranges and feed through termleaf.CutLeaves.
	var storeID [16]byte
	storeID[0] = 0x5a
	hasLive := func(tileID uint32) bool { _, ok := live[tileID]; return ok }
	liveLookup := func(tileID uint32) *[termleaf.TileChunks]uint64 { return live[tileID] }

	var allTerms []termleaf.Term
	var prevKey []byte
	gotRows := make(map[string]int)
	for ri := range order.Ranges {
		r := &order.Ranges[ri]
		if err := r.EachRun(storeID, hasLive, func(run *TermRun, _, _ bool) error {
			for _, tm := range run.Terms {
				if prevKey != nil && bytes.Compare(prevKey, tm.Key.Canonical) >= 0 {
					return fmt.Errorf("non-strict term order at range %d", ri)
				}
				prevKey = bytes.Clone(tm.Key.Canonical)
				ps := make([]termleaf.LeafPosting, len(tm.Postings))
				copy(ps, tm.Postings)
				for _, p := range ps {
					gotRows[string(tm.Key.Canonical)] += bits.OnesCount64(p.Chunk0Bits)
				}
				allTerms = append(allTerms, termleaf.Term{
					Key:      termleaf.AdmittedKeyRecord(storeID, bytes.Clone(tm.Key.Canonical)),
					Postings: ps,
				})
			}
			return nil
		}); err != nil {
			t.Fatalf("range %d EachRun: %v", ri, err)
		}
	}

	if len(gotRows) != len(wantRows) {
		t.Fatalf("term count mismatch: got %d want %d", len(gotRows), len(wantRows))
	}
	for k, want := range wantRows {
		if gotRows[k] != want {
			t.Fatalf("row count mismatch for %x: got %d want %d", k, gotRows[k], want)
		}
	}

	// Cut into real termleaf VJTL/VJDS leaves and verify every term round-trips.
	budget := termleaf.PackCutBudget(16384)
	var leafCount int
	found := make(map[string]bool, len(allTerms))
	if err := termleaf.CutLeaves(allTerms, budget, func(slice []termleaf.Term, _ bool) error {
		leafCount++
		encoded, err := termleaf.Append(nil, storeID, slice)
		if err != nil {
			return err
		}
		view, err := termleaf.Open(encoded, storeID, liveLookup)
		if err != nil {
			return err
		}
		for _, tm := range slice {
			if _, ok := view.Lookup(tm.Key.Canonical); !ok {
				return fmt.Errorf("leaf lookup missed %x", tm.Key.Canonical)
			}
			found[string(tm.Key.Canonical)] = true
		}
		return nil
	}); err != nil {
		t.Fatalf("CutLeaves: %v", err)
	}
	if leafCount == 0 || len(found) != len(allTerms) {
		t.Fatalf("CutLeaves roundtrip mismatch: leaves=%d found=%d want=%d", leafCount, len(found), len(allTerms))
	}

	// Duplicate bucket ID fails closed.
	if _, err := OrderBuckets([]Bucket{buckets[0], buckets[0]}); !errors.Is(err, ErrDuplicateBucket) {
		t.Fatalf("expected ErrDuplicateBucket, got %v", err)
	}
	// Missing live tile fails closed.
	if err := order.Ranges[0].EachRun(storeID, func(uint32) bool { return false }, func(*TermRun, bool, bool) error { return nil }); !errors.Is(err, ErrMissingLiveTile) {
		t.Fatalf("expected ErrMissingLiveTile, got %v", err)
	}
}

func TestValidateUniqueAndFindOwner(t *testing.T) {
	var sc BucketScratch
	kNull := mustTermKey(t, nullComp(), intComp(1))
	kPartial := mustTermKey(t, intComp(5))
	kFullA := mustTermKey(t, intComp(10), strComp("x"))
	kFullB := mustTermKey(t, intComp(20), strComp("y"))

	sc.Add(kNull, 0)
	sc.Add(kNull, 1) // NULL component repeats: allowed!
	sc.Add(kPartial, 2)
	sc.Add(kPartial, 3) // partial arity repeats: allowed!
	sc.Add(kFullA, 4)
	p0, ks0 := sc.Build()

	sc.Reset()
	sc.Add(kFullB, 7)
	p1, ks1 := sc.Build()

	order, err := OrderBuckets([]Bucket{
		{ID: 3, Postings: p0, Keys: ks0},
		{ID: 9, Postings: p1, Keys: ks1},
	})
	if err != nil {
		t.Fatal(err)
	}
	if dup, err := order.ValidateUnique(2); err != nil || dup != nil {
		t.Fatalf("ValidateUnique = (%x, %v), want (nil, nil)", dup, err)
	}
	if owner, ok := order.FindOwner(kFullA); !ok || owner != 3 {
		t.Fatalf("FindOwner(kFullA) = (%d, %v), want (3, true)", owner, ok)
	}
	if owner, ok := order.FindOwner(kFullB); !ok || owner != 9 {
		t.Fatalf("FindOwner(kFullB) = (%d, %v), want (9, true)", owner, ok)
	}
	if _, ok := order.FindOwner(mustTermKey(t, intComp(999), strComp("z"))); ok {
		t.Fatal("expected FindOwner to return false for missing term")
	}

	// Duplicate non-NULL full-arity term across buckets must fail with ErrDuplicateTerm.
	sc.Reset()
	sc.Add(kFullA, 5)
	pDup, ksDup := sc.Build()
	orderDup, err := OrderBuckets([]Bucket{
		{ID: 1, Postings: p0, Keys: ks0},
		{ID: 2, Postings: pDup, Keys: ksDup},
	})
	if err != nil {
		t.Fatal(err)
	}
	dup, err := orderDup.ValidateUnique(2)
	if !errors.Is(err, ErrDuplicateTerm) || !bytes.Equal(dup, kFullA) {
		t.Fatalf("ValidateUnique dup = (%x, %v), want (%x, ErrDuplicateTerm)", dup, err, kFullA)
	}

	// Invalid canonical key must fail with ErrInvalidTerm.
	sc.Reset()
	sc.Add([]byte{0xff, 0x01}, 0)
	pBad, ksBad := sc.Build()
	orderBad, err := OrderBuckets([]Bucket{{ID: 0, Postings: pBad, Keys: ksBad}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := orderBad.ValidateUnique(1); !errors.Is(err, ErrInvalidTerm) {
		t.Fatalf("ValidateUnique invalid = %v, want ErrInvalidTerm", err)
	}
}

func TestEachInParallel(t *testing.T) {
	sentinel := errors.New("boom")
	err := EachInParallel(4, 32, func(_, i int) error {
		if i == 11 {
			return sentinel
		}
		return nil
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("EachInParallel err = %v, want sentinel", err)
	}
}

func TestBucketScratchEmptyKey(t *testing.T) {
	var sc BucketScratch
	if !sc.Add(nil, 1) || !sc.Add(nil, 65) || !sc.Add([]byte("a"), 2) || !sc.Add([]byte("a"), 130) {
		t.Fatal("Add failed unexpectedly")
	}
	postings, keys := sc.Build()
	b := Bucket{ID: 1, Postings: postings, Keys: keys}

	if got := b.TermRows(nil); got != 2 {
		t.Fatalf("TermRows(empty) = %d, want 2", got)
	}
	if got := b.TermRows([]byte("a")); got != 2 {
		t.Fatalf("TermRows(a) = %d, want 2", got)
	}

	type walked struct {
		key   string
		masks [4]uint64
		rows  int
	}
	var got []walked
	for w := b.Walk(); w.Next(); {
		got = append(got, walked{key: string(w.Key()), masks: w.Masks(), rows: w.Rows()})
	}
	if len(got) != 2 {
		t.Fatalf("Walk yielded %d terms, want 2: %+v", len(got), got)
	}
	if got[0].key != "" || got[0].rows != 2 || got[0].masks != ([4]uint64{1 << 1, 1 << 1}) {
		t.Fatalf("unexpected empty term walk: %+v", got[0])
	}
	if got[1].key != "a" || got[1].rows != 2 || got[1].masks != ([4]uint64{0: 1 << 2, 2: 1 << 2}) {
		t.Fatalf("unexpected 'a' term walk: %+v", got[1])
	}
}
