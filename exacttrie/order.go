package exacttrie

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"errors"
	"math"
	mathbits "math/bits"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/thesyncim/vibekit/cores"
	"github.com/thesyncim/vibetin/termleaf"
)

const (
	// DefaultRangePostings is the minimum posting count worth splitting into
	// an independent sorted range.
	DefaultRangePostings = 4 << 10

	// DefaultRangesPerWorker evens out skewed ranges across parallel workers.
	DefaultRangesPerWorker = 4
)

var (
	// ErrRangeOverflow reports that the encoded keys of one range exceed uint32 indexing.
	ErrRangeOverflow = errors.New("exacttrie: exact terms of one range exceed uint32 bound")

	// ErrDuplicateBucket reports duplicate bucket IDs passed to [OrderBuckets].
	ErrDuplicateBucket = errors.New("exacttrie: duplicate bucket ID")

	// ErrMissingLiveTile reports a posting whose tile ID failed the caller's live-tile check.
	ErrMissingLiveTile = errors.New("exacttrie: posting references missing live tile")

	// ErrInvalidTerm reports a non-canonical term encountered during unique validation.
	ErrInvalidTerm = errors.New("exacttrie: invalid canonical exact term")

	// ErrDuplicateTerm reports a non-NULL full-arity term present on two or more rows.
	ErrDuplicateTerm = errors.New("exacttrie: duplicate canonical term")
)

var chunk0LiveSentinel = [termleaf.TileChunks]uint64{0: ^uint64(0)}

func chunk0Posting(tileID uint32, mask uint64) termleaf.LeafPosting {
	return termleaf.LeafPosting{
		Posting:    termleaf.Posting{TileID: tileID, Rows: uint16(mathbits.OnesCount64(mask))},
		Live:       &chunk0LiveSentinel,
		Chunk0Bits: mask,
		Chunk0Only: true,
	}
}

// Posting names the rows of one 64-slot quadrant of a 256-slot bucket that
// carry a term. Key bytes live in the owning [Bucket.Keys] arena.
type Posting struct {
	Bits     uint64
	Key      uint32
	KeyLen   uint16
	Quadrant uint8
}

// Bucket holds the sorted, coalesced postings of one primary bucket (identified
// by ID). Postings are ordered by term bytes, then quadrant; postings sharing
// a term share the same Key offset in Keys.
type Bucket struct {
	ID       uint32
	Postings []Posting
	Keys     []byte
}

// Key returns the borrowed canonical term bytes for posting p.
func (b *Bucket) Key(p *Posting) []byte {
	return b.Keys[p.Key : p.Key+uint32(p.KeyLen) : p.Key+uint32(p.KeyLen)]
}

// TermRows returns how many rows in the bucket carry term.
func (b *Bucket) TermRows(term []byte) (rows int) {
	at, _ := slices.BinarySearchFunc(b.Postings, term, func(p Posting, target []byte) int {
		return bytes.Compare(b.Key(&p), target)
	})
	for ; at < len(b.Postings) && bytes.Equal(b.Key(&b.Postings[at]), term); at++ {
		rows += mathbits.OnesCount64(b.Postings[at].Bits)
	}
	return rows
}

// Walk returns an iterator visiting each unique term in b in sorted order.
func (b *Bucket) Walk() TermWalk {
	return TermWalk{bucket: b}
}

// TermWalk visits the unique terms of a [Bucket] in sorted order, aggregating
// each term's four 64-slot quadrant masks.
type TermWalk struct {
	bucket *Bucket
	at     int
	key    []byte
	masks  [4]uint64
}

// Next advances to the next unique term, returning false when exhausted.
func (w *TermWalk) Next() bool {
	postings := w.bucket.Postings
	if w.at == len(postings) {
		return false
	}
	first := &postings[w.at]
	w.key, w.masks = w.bucket.Key(first), [4]uint64{}
	for ; w.at < len(postings) && postings[w.at].Key == first.Key && postings[w.at].KeyLen == first.KeyLen; w.at++ {
		w.masks[postings[w.at].Quadrant] = postings[w.at].Bits
	}
	return true
}

// Key returns the current term's canonical bytes.
func (w *TermWalk) Key() []byte { return w.key }

// Masks returns the four 64-slot quadrant bitmasks for the current term.
func (w *TermWalk) Masks() [4]uint64 { return w.masks }

// Rows returns the total row count across all four quadrants of the current term.
func (w *TermWalk) Rows() (rows int) {
	for _, m := range w.masks {
		rows += mathbits.OnesCount64(m)
	}
	return rows
}

// BucketScratch collects (term key, 8-bit slot) pairs for one bucket and
// sorts/coalesces them into a compact [Bucket] payload with shared term keys.
type BucketScratch struct {
	rows []Posting
	keys []byte
}

// Reset clears the accumulated postings while keeping backing capacity.
func (s *BucketScratch) Reset() {
	s.rows, s.keys = s.rows[:0], s.keys[:0]
}

// Add appends one (key, slot) posting. Returns false if key exceeds uint16
// length or the scratch key arena would overflow uint32.
func (s *BucketScratch) Add(key []byte, slot uint8) bool {
	if len(key) > math.MaxUint16 || uint64(len(s.keys))+uint64(len(key)) > math.MaxUint32 {
		return false
	}
	s.rows = append(s.rows, Posting{
		Bits:     1 << (slot & 63),
		Key:      uint32(len(s.keys)),
		KeyLen:   uint16(len(key)),
		Quadrant: slot >> 6,
	})
	s.keys = append(s.keys, key...)
	return true
}

// Build sorts and coalesces all accumulated postings into owned slices ready
// to populate a [Bucket]. Returns (nil, nil) if no postings were added.
func (s *BucketScratch) Build() ([]Posting, []byte) {
	if len(s.rows) == 0 {
		return nil, nil
	}
	key := func(p *Posting) []byte { return s.keys[p.Key : p.Key+uint32(p.KeyLen)] }
	slices.SortFunc(s.rows, func(a, b Posting) int {
		if order := bytes.Compare(key(&a), key(&b)); order != 0 {
			return order
		}
		return cmp.Compare(a.Quadrant, b.Quadrant)
	})
	count, size := 0, 0
	for i := range s.rows {
		row := &s.rows[i]
		if i != 0 {
			last := &s.rows[count-1]
			if bytes.Equal(key(last), key(row)) {
				if last.Quadrant == row.Quadrant {
					last.Bits |= row.bits()
					continue
				}
				row.Key = last.Key
			} else {
				size += int(row.KeyLen)
			}
		} else {
			size = int(row.KeyLen)
		}
		s.rows[count] = *row
		count++
	}
	postings, keys := make([]Posting, count), make([]byte, 0, size)
	for i := range postings {
		postings[i] = s.rows[i]
		if i != 0 && s.rows[i].Key == s.rows[i-1].Key && s.rows[i].KeyLen == s.rows[i-1].KeyLen {
			postings[i].Key = postings[i-1].Key
			continue
		}
		postings[i].Key = uint32(len(keys))
		keys = append(keys, key(&s.rows[i])...)
	}
	return postings, keys
}

func (p *Posting) bits() uint64 { return p.Bits }

// Item is one posting inside a sorted [Range]. Prefix holds the big-endian
// first 8 bytes after the range's shared key prefix for fast comparison.
type Item struct {
	Prefix uint64
	Bits   uint64
	Key    uint32
	KeyLen uint32
	Tile   uint32 // bucketID<<2 | quadrant
}

// Range holds postings ordered by term bytes, then tile ID, owning its own
// contiguous key arena for cache-friendly sorting and run cutting.
type Range struct {
	Items []Item
	Keys  []byte
}

// Key returns the borrowed canonical term bytes for item.
func (r *Range) Key(item *Item) []byte {
	return r.Keys[item.Key : item.Key+item.KeyLen : item.Key+item.KeyLen]
}

// TermEnd returns the exclusive index ending the run of items sharing the term
// of r.Items[at].
func (r *Range) TermEnd(at int) int {
	first, key := &r.Items[at], r.Key(&r.Items[at])
	end := at + 1
	for end < len(r.Items) && r.Items[end].Prefix == first.Prefix && bytes.Equal(r.Key(&r.Items[end]), key) {
		end++
	}
	return end
}

// TermRun groups consecutive [termleaf.Term] values and their backing
// [termleaf.LeafPosting] slice between two content-defined run cuts.
type TermRun struct {
	Terms    []termleaf.Term
	Postings []termleaf.LeafPosting
}

// EachRun partitions r's terms at deterministic [termleaf.RunCut] boundaries
// and passes each run to do. cut reports whether the run begins at a cut point
// (the first run may continue an open run from the preceding range); last
// reports whether the run is the final run of r. A run's backing slices are
// reused on the next iteration unless cleared by do.
func (r *Range) EachRun(
	storeID [16]byte,
	hasLive func(tileID uint32) bool,
	do func(run *TermRun, cut, last bool) error,
) error {
	var run TermRun
	cut := false
	for at := 0; at < len(r.Items); {
		record := termleaf.AdmittedKeyRecord(storeID, r.Key(&r.Items[at]))
		if termleaf.RunCut(record.RouteHash) {
			if len(run.Terms) != 0 {
				if err := do(&run, cut, false); err != nil {
					return err
				}
				run.Terms, run.Postings = run.Terms[:0], run.Postings[:0]
			}
			cut = true
		}
		end, first := r.TermEnd(at), len(run.Postings)
		for i := at; i < end; i++ {
			item := &r.Items[i]
			if !hasLive(item.Tile) {
				return ErrMissingLiveTile
			}
			run.Postings = append(run.Postings, chunk0Posting(item.Tile, item.Bits))
		}
		run.Terms = append(run.Terms, termleaf.Term{
			Key:      record,
			Postings: run.Postings[first:len(run.Postings):len(run.Postings)],
		})
		at = end
	}
	if len(run.Terms) == 0 {
		return nil
	}
	return do(&run, cut, true)
}

// Order holds postings from all buckets partitioned into contiguous,
// non-overlapping sorted [Range] slices.
type Order struct {
	IDs     []uint32
	Buckets []Bucket
	Ranges  []Range
}

// OrderBuckets partitions and sorts postings from all buckets using
// [cores.Count] workers. Bucket IDs must be unique.
func OrderBuckets(buckets []Bucket) (*Order, error) {
	return OrderBucketsWithWorkers(buckets, cores.Count())
}

// OrderBucketsWithWorkers partitions and sorts postings from all buckets using
// up to workers goroutines. Bucket IDs must be unique.
func OrderBucketsWithWorkers(buckets []Bucket, workers int) (*Order, error) {
	if workers <= 0 {
		workers = cores.Count()
	}
	if workers < 1 {
		workers = 1
	}
	order := &Order{
		IDs:     make([]uint32, len(buckets)),
		Buckets: make([]Bucket, len(buckets)),
	}
	copy(order.Buckets, buckets)
	slices.SortFunc(order.Buckets, func(a, b Bucket) int {
		return cmp.Compare(a.ID, b.ID)
	})
	total := 0
	for i := range order.Buckets {
		if i > 0 && order.Buckets[i].ID == order.Buckets[i-1].ID {
			return nil, ErrDuplicateBucket
		}
		order.IDs[i] = order.Buckets[i].ID
		total += len(order.Buckets[i].Postings)
	}
	if total == 0 {
		return order, nil
	}
	bounds := order.rangeBounds(min(workers*DefaultRangesPerWorker, total/DefaultRangePostings+1), total)

	// Each bucket is already sorted, so every range owns one contiguous run.
	starts := make([]uint32, len(order.Buckets)*(len(bounds)+2))
	at := func(source int) []uint32 { return starts[source*(len(bounds)+2):][:len(bounds)+2] }
	_ = EachInParallel(workers, len(order.Buckets), func(_, source int) error {
		bucket, runs := &order.Buckets[source], at(source)
		from := 0
		for i, bound := range bounds {
			n, _ := slices.BinarySearchFunc(bucket.Postings[from:], bound, func(p Posting, target []byte) int {
				return bytes.Compare(bucket.Key(&p), target)
			})
			from += n
			runs[i+1] = uint32(from)
		}
		runs[len(bounds)+1] = uint32(len(bucket.Postings))
		return nil
	})
	order.Ranges = make([]Range, len(bounds)+1)
	err := EachInParallel(workers, len(order.Ranges), func(_, r int) error {
		count, size := 0, 0
		var low, high []byte
		for source := range order.Buckets {
			first, end := at(source)[r], at(source)[r+1]
			if first == end {
				continue
			}
			count += int(end - first)
			bucket := &order.Buckets[source]
			last := &bucket.Postings[end-1]
			size += int(last.Key) + int(last.KeyLen) - int(bucket.Postings[first].Key)
			if key := bucket.Key(&bucket.Postings[first]); low == nil || bytes.Compare(key, low) < 0 {
				low = key
			}
			if key := bucket.Key(last); high == nil || bytes.Compare(key, high) > 0 {
				high = key
			}
		}
		shared := 0
		for shared < min(len(low), len(high)) && low[shared] == high[shared] {
			shared++
		}
		if uint64(size) > math.MaxUint32 {
			return ErrRangeOverflow
		}
		part := Range{Items: make([]Item, 0, count), Keys: make([]byte, 0, size)}
		for source := range order.Buckets {
			first, end := at(source)[r], at(source)[r+1]
			if first == end {
				continue
			}
			bucket := &order.Buckets[source]
			last := &bucket.Postings[end-1]
			from := bucket.Postings[first].Key
			moved := uint32(len(part.Keys))
			part.Keys = append(part.Keys, bucket.Keys[from:last.Key+uint32(last.KeyLen)]...)
			for i := first; i < end; i++ {
				posting := &bucket.Postings[i]
				item := Item{
					Bits:   posting.Bits,
					Key:    posting.Key - from + moved,
					KeyLen: uint32(posting.KeyLen),
					Tile:   order.IDs[source]<<2 | uint32(posting.Quadrant),
				}
				var prefix [8]byte
				copy(prefix[:], part.Key(&item)[shared:])
				item.Prefix = binary.BigEndian.Uint64(prefix[:])
				part.Items = append(part.Items, item)
			}
		}
		slices.SortFunc(part.Items, func(a, b Item) int {
			if a.Prefix != b.Prefix {
				return cmp.Compare(a.Prefix, b.Prefix)
			}
			if n := bytes.Compare(part.Key(&a), part.Key(&b)); n != 0 {
				return n
			}
			return cmp.Compare(a.Tile, b.Tile)
		})
		order.Ranges[r] = part
		return nil
	})
	if err != nil {
		return nil, err
	}
	return order, nil
}

func (o *Order) rangeBounds(count, total int) [][]byte {
	if count < 2 {
		return nil
	}
	step := max(1, total/(count*64))
	sample := make([][]byte, 0, total/step+1)
	skip := 0
	for i := range o.Buckets {
		bucket := &o.Buckets[i]
		for ; skip < len(bucket.Postings); skip += step {
			sample = append(sample, bucket.Key(&bucket.Postings[skip]))
		}
		skip -= len(bucket.Postings)
	}
	slices.SortFunc(sample, bytes.Compare)
	bounds := make([][]byte, 0, count-1)
	for i := 1; i < count; i++ {
		bound := sample[i*len(sample)/count]
		if len(bounds) == 0 || !bytes.Equal(bounds[len(bounds)-1], bound) {
			bounds = append(bounds, bound)
		}
	}
	return bounds
}

// ValidateUnique checks that no non-NULL full-arity term appears on two rows.
// Following SQL unique semantics, terms containing any NULL component or fewer
// than arity components are allowed to repeat. Returns the first duplicate key
// and [ErrDuplicateTerm] on violation, or [ErrInvalidTerm] on a malformed key.
func (o *Order) ValidateUnique(arity int) ([]byte, error) {
	return o.ValidateUniqueWithWorkers(arity, cores.Count())
}

// ValidateUniqueWithWorkers is [Order.ValidateUnique] using up to workers goroutines.
func (o *Order) ValidateUniqueWithWorkers(arity, workers int) ([]byte, error) {
	if o == nil || len(o.Ranges) == 0 {
		return nil, nil
	}
	if workers <= 0 {
		workers = cores.Count()
	}
	if workers < 1 {
		workers = 1
	}
	duplicates := make([][]byte, len(o.Ranges))
	if err := EachInParallel(workers, len(o.Ranges), func(_, i int) error {
		r := &o.Ranges[i]
		for at := 0; at < len(r.Items); {
			item, end := &r.Items[at], r.TermEnd(at)
			key := r.Key(item)
			count, containsNull, valid := termleaf.KeyArity(key)
			if !valid {
				return ErrInvalidTerm
			}
			if !containsNull && count == arity {
				if end-at > 1 || item.Bits&(item.Bits-1) != 0 {
					duplicates[i] = key
					return nil
				}
			}
			at = end
		}
		return nil
	}); err != nil {
		return nil, err
	}
	for _, key := range duplicates {
		if key != nil {
			return bytes.Clone(key), ErrDuplicateTerm
		}
	}
	return nil, nil
}

// FindOwner returns the bucket ID containing term (if present in o). Intended
// for unique indexes after [Order.ValidateUnique] succeeds.
func (o *Order) FindOwner(term []byte) (uint32, bool) {
	if o == nil {
		return 0, false
	}
	for i := range o.Ranges {
		r := &o.Ranges[i]
		if len(r.Items) == 0 || bytes.Compare(r.Key(&r.Items[len(r.Items)-1]), term) < 0 {
			continue
		}
		at, ok := slices.BinarySearchFunc(r.Items, term, func(item Item, target []byte) int {
			return bytes.Compare(r.Key(&item), target)
		})
		if !ok {
			return 0, false
		}
		return r.Items[at].Tile >> 2, true
	}
	return 0, false
}

// EachInParallel invokes do(worker, i) for every i in [0, count) using at most
// workers goroutines and returns the first non-nil error.
func EachInParallel(workers, count int, do func(worker, i int) error) error {
	workers = min(workers, count)
	if workers <= 1 {
		for i := range count {
			if err := do(0, i); err != nil {
				return err
			}
		}
		return nil
	}
	var (
		next   atomic.Int64
		group  sync.WaitGroup
		once   sync.Once
		failed error
	)
	run := func(worker int) {
		for {
			i := int(next.Add(1)) - 1
			if i >= count {
				return
			}
			if err := do(worker, i); err != nil {
				once.Do(func() { failed = err })
				next.Store(int64(count))
				return
			}
		}
	}
	for worker := 1; worker < workers; worker++ {
		group.Go(func() { run(worker) })
	}
	run(0)
	group.Wait()
	return failed
}
