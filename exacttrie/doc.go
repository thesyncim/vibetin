// Package exacttrie provides a storage-independent static field-path prefix
// trie, zero-allocation RFC 6901 JSON field extractor, shared-prefix canonical
// exact-term DAG encoder, typed-column fast path, and parallel posting-bucket
// ordering / range-partitioning / run-cutting primitives compatible with
// [github.com/thesyncim/vibetin/termleaf].
//
// All code in this package is pure Go with zero CGO, zero unsafe usage, and
// zero background goroutines. Once compiled by [Compile], a [*Plan] is
// immutable and safe for concurrent use across goroutines (each caller owns
// its [ExtractScratch] or [TermScratch]).
package exacttrie
