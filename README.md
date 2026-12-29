# vibetin

Pure-Go, zero-CGO SIMD full-text search, PostgreSQL `tsvector`/`tsquery`, trigram, and exact-term inverted-index leaf & prefix-trie engine (`tin`, `pgfts`, `trgm`, `termleaf`, `exacttrie`) built on [`github.com/thesyncim/vibekit`](https://github.com/thesyncim/vibekit), [`github.com/thesyncim/vibemem`](https://github.com/thesyncim/vibemem), and [`github.com/thesyncim/vibecodec`](https://github.com/thesyncim/vibecodec).

## Guarantees

- **Go 1.27+, zero CGO**: builds cleanly with `CGO_ENABLED=0` across `linux/amd64`, `linux/arm64`, `linux/386`, `windows/amd64`, and `windows/386`.
- **Minimal dependencies**: only `github.com/thesyncim/vibekit v0.3.1`, `github.com/thesyncim/vibemem v0.2.0`, and `github.com/thesyncim/vibecodec v0.5.0` (no duplicate byte maps, CRC32C tables, filter bitsets, BP128 packers, or off-heap slab allocators).
- **Zero steady-state allocations**: caller-owned scratch buffers, pointer-free (`noscan`) flat slices, pooled stream buffers, and off-heap `vibemem.TieredSlab` scratch for `>= 64 KiB` stream I/O.
- **Hardware SIMD with bit-identical scalar fallbacks**: optional Go 1.27 `GOEXPERIMENT=simd` (`simd/archsimd`) kernels on `arm64` (NEON) and `amd64` (AVX2 runtime-gated).

## Packages

| Package | Purpose |
| :--- | :--- |
| [`tin`](tin/) | Positional inverted index, PlanetScale-TIN-compatible tokenizer & TINQL evaluator, BM25 / Block-Max WAND scoring, Portuguese analyzer, multi-field & distributed scatter-gather, `.tinF` streaming sealed reader/writer, `tinI` snapshot wire format |
| [`pgfts`](pgfts/) | PostgreSQL-compatible `tsvector` / `tsquery` parsing, `simple`/`english`/`portuguese` configs, `@@` match, `ts_rank`, `ts_rank_cd`, `ts_headline`, `PGB1` BP128 index + Block-Max WAND BM25, delta overlay, and `tin` query compiler |
| [`trgm`](trgm/) | `pg_trgm`-compatible trigram extraction, `LIKE`/`ILIKE` substring search, `%` similarity & `<->` Top-K KNN, BP128 + delta-varint postings, SIMD posting intersection, and `.vtrgm` atomic persistence |
| [`termleaf`](termleaf/) | Zero-`unsafe`, storage-independent exact-term inverted-index leaf codecs (`VJTL` prefix-compressed restart-key leaves + BP128 non-contiguous posting blocks + `VJDS` dense fixed-width leaves), canonical compound scalar keys (`vibekit/orderedkey`, `KeyArity`, `AdmittedKeyRecord`), SipHash-1-3 routing, deterministic content-defined leaf cutting, `RangeBounds`/`VisitRangeMasks`/`AppendKeyAt`/`Seek`/`OpenBuilt`, and pluggable `AdaptiveCodec` for `VJTP` tile postings |
| [`exacttrie`](exacttrie/) | Zero-`unsafe`, storage-independent static RFC 6901 field-path prefix trie, single-pass zero-copy JSON extractor (8-byte SWAR plain-ASCII scan), shared-prefix canonical-term DAG encoder, typed-column fast path, and parallel posting-bucket coalescing/range-partitioning/`termleaf.RunCut` cutting with SQL NULL-permitting uniqueness validation |

Internal support packages under `internal/`:
- `internal/idxutil` — compact pointer-free `IDMap`, `FlatMap`, and `TermMap` used by `trgm`
- `internal/idxutil/indexfile` — atomic temp-file write + fsync + rename helper
- `internal/indexio` — streaming Castagnoli CRC-32C reader backed by `vibekit/crc32c`
- `internal/pool` — bounded, poison-aware typed `sync.Pool` and `BytePool` backed by `vibekit/bufpoison`

## Quickstart

```go
package main

import (
	"fmt"

	"github.com/thesyncim/vibetin/pgfts"
	"github.com/thesyncim/vibetin/tin"
	"github.com/thesyncim/vibetin/trgm"
)

func main() {
	// 1. TIN positional inverted index & BM25 scoring
	ix := tin.NewIndex()
	ix.Add(1, "pure Go full-text search engine")
	ix.Add(2, "inverted index with BM25 scoring")
	q, err := ix.ParseTINQL(`"full-text search"`)
	if err != nil {
		panic(err)
	}
	fmt.Println("tin hits:", ix.Score(q, 5, nil))

	// 2. PostgreSQL tsvector / tsquery matching & ranking
	var v pgfts.TSVector
	var tq pgfts.TSQuery
	pgfts.ToTSVectorInto(&v, pgfts.ConfigEnglish, "The quick brown foxes jumped over the lazy dogs")
	if err := pgfts.ToTSQueryInto(&tq, pgfts.ConfigEnglish, "fox & jumping"); err != nil {
		panic(err)
	}
	fmt.Println("pgfts match:", pgfts.Match(&v, &tq))

	// 3. Trigram Top-K similarity search
	idx := trgm.New(trgm.Config{})
	idx.Insert(1, "postgresql")
	idx.Insert(2, "postmaster")
	idx.Insert(3, "sqlite")
	scratch := trgm.NewSearchScratch()
	fmt.Println("trgm top:", idx.SearchTopKInto("postgres", 2, nil, scratch))
}
```

## Benchmarks

Measured on **Apple M4 Max**, `go1.27.0 darwin/arm64`, `GOEXPERIMENT=simd`, `-benchtime=500ms`:

| Package | Benchmark | Time | Throughput | Allocs |
| :--- | :--- | ---: | ---: | ---: |
| `tin` | `FoldASCIIWide/bytes_1024` | 28.69 ns/op | 35,690.02 MB/s | 0 B/op, 0 allocs |
| `tin` | `FoldASCIIWide/string_1024` | 31.44 ns/op | 32,573.25 MB/s | 0 B/op, 0 allocs |
| `tin` | `Scan` | 8,238 ns/op | 665.18 MB/s | 0 B/op, 0 allocs |
| `tin` | `BM25Wide` | 1,027 ns/op | — | 0 B/op, 0 allocs |
| `tin` | `SealedStreamTopK` | 1,474 ns/op | — | 0 B/op, 0 allocs |
| `tin` | `ScoreTopKUniformSealed` | 7,825 ns/op | — | 0 B/op, 0 allocs |
| `tin` | `WandTopKSOTA` | 22,638 ns/op | — | 0 B/op, 0 allocs |
| `pgfts` | `MatchBoolean` | 26.77 ns/op | — | 0 B/op, 0 allocs |
| `pgfts` | `Rank` | 70.63 ns/op | — | 0 B/op, 0 allocs |
| `pgfts` | `RankCD` | 158.3 ns/op | — | 0 B/op, 0 allocs |
| `pgfts` | `ParseTSQueryInto` | 124.2 ns/op | — | 0 B/op, 0 allocs |
| `pgfts` | `ToTSVectorIntoEnglish` | 1,009 ns/op | — | 0 B/op, 0 allocs |
| `pgfts` | `ToTSVectorIntoPortuguese` | 1,038 ns/op | — | 0 B/op, 0 allocs |
| `pgfts` | `BP128Unpack128/bw=08` | 7.857 ns/op | — | 0 B/op, 0 allocs |
| `pgfts` | `BP128Unpack128/bw=16` | 7.517 ns/op | — | 0 B/op, 0 allocs |
| `trgm` | `SIMDIntersect/Count_Skewed_16x4096_SIMD` | 101.2 ns/op | 27.0x vs scalar (2,737 ns) | 0 B/op, 0 allocs |
| `trgm` | `SIMDIntersect/Count_Balanced_256x256_SIMD` | 196.3 ns/op | 2.3x vs scalar (456.9 ns) | 0 B/op, 0 allocs |
| `trgm` | `BP128Decode/bw8_SIMD` | 21.85 ns/op | 3.0x vs scalar (66.48 ns) | 0 B/op, 0 allocs |
| `trgm` | `BP128Decode/bw12_SIMD` | 24.66 ns/op | 3.3x vs scalar (81.37 ns) | 0 B/op, 0 allocs |
| `trgm` | `Similarity` | 68.62 ns/op | — | 0 B/op, 0 allocs |
| `trgm` | `ExtractPatternTrigramsInto` | 104.4 ns/op | — | 0 B/op, 0 allocs |
| `termleaf` | `HotEquality/high-cardinality/one-wide-mask` | 16.93 ns/op | — | 0 B/op, 0 allocs |
| `termleaf` | `HotEquality/high-cardinality/singleton` | 18.66 ns/op | — | 0 B/op, 0 allocs |
| `termleaf` | `HotEquality/low-cardinality/singleton` | 93.35 ns/op | — | 0 B/op, 0 allocs |
| `termleaf` | `HotEquality/low-cardinality/one-wide-mask` | 99.83 ns/op | — | 0 B/op, 0 allocs |
| `termleaf` | `LeafBytes/low-cardinality/singleton` | 1.156 B/posting | 74 B total (64 postings) | 0 B/op, 0 allocs |
| `termleaf` | `LeafBytes/low-cardinality/one-wide-mask` | 1.266 B/posting | 81 B total (64 postings) | 0 B/op, 0 allocs |
| `termleaf` | `BP128NonContiguous/ForEach/Direct1_gap1to8_sameRow` | 17,733 ns/op | 512 postings | 0 B/op, 0 allocs |
| `termleaf` | `BP128NonContiguous/ForEach/DirectN1_gap1to8_sameMask` | 15,736 ns/op | 512 postings | 0 B/op, 0 allocs |
| `exacttrie` | `PlanTrieDAG/TypedDAG_8Indexes` | 270.2 ns/op | 8 composite indexes | 0 B/op, 0 allocs |
| `exacttrie` | `PlanTrieDAG/INSERT` | 706.5 ns/op | 10 overlapping indexes | 0 B/op, 0 allocs |
| `exacttrie` | `PlanTrieDAG/PartialUPDATE` | 1,087 ns/op | 3/10 indexes evaluated | 0 B/op, 0 allocs |
| `exacttrie` | `PlanTrieDAG/UnchangedUPDATE` | 688.5 ns/op | 0/10 indexes evaluated | 0 B/op, 0 allocs |
| `exacttrie` | `PlanTrieDAG/DeriveLeaf256` | 132,414 ns/op | 256 docs × 10 indexes | 0 B/op, 0 allocs |

## Documentation

- [Documentation Index](docs/README.md)
- [Architecture](docs/architecture.md)
- [API Reference](docs/api.md)
- [Testing & Verification](docs/testing.md)

## Verification

```bash
go vet ./...
go test -race -count=1 ./...
GOEXPERIMENT=simd go test -count=1 ./...
go test -run=^$ -fuzz=FuzzParseAndFold -fuzztime=2s ./tin
go test -run=^$ -fuzz=FuzzParseAndEval -fuzztime=2s ./pgfts
go test -run=^$ -fuzz=FuzzExtractAndCodec -fuzztime=2s ./trgm
go test -run=^$ -fuzz=FuzzOpenLeaf -fuzztime=2s ./termleaf
go test -run=^$ -fuzz=FuzzBP128 -fuzztime=2s ./termleaf
go test -run=^$ -fuzz=FuzzExtractAndEncode -fuzztime=2s ./exacttrie
```

## License

[MIT](LICENSE)
