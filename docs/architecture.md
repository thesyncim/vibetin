# Architecture

`vibetin` provides three focused, zero-CGO search engines built on `github.com/thesyncim/vibekit` (`bytemap`, `crc32c`, `filterset`, `flatmap`, `bufpoison`) and `github.com/thesyncim/vibemem` (`TieredSlab`, `SlabLease`).

## `tin` — Positional Inverted Index & TINQL

- **Tokenization & folding**: streams folded FNV-1a/64 term hashes and 0-based positions to a callback with zero steady-state heap allocations. Supports `AnalyzerDefault` (case and Latin-1 accent folding) and Portuguese unaccenting, stopword removal, and RSLP/Snowball stemming (`PortugueseAnalyzer`, `PortWordCache`).
- **In-memory index (`Index`)**: stores per-term positional postings, document lengths, and a compact pointer-free vocabulary (`CompactDict`: sorted hashes, byte offsets, single byte arena). `Seal` converts mutable open posting lists into compact delta-coded blocks (`d-1` docID gaps, `tf-1` frequency coding).
- **Query engine & scoring**: `ParseTINQL` parses terms, phrases with slop, boolean (`AND`/`OR`/`AND NOT`), match-all, fuzzy, wildcard, range, proximity, span relations, and positional filters. `Match` and `Score` support `filterset.FilterSet` pushdown, Block-Max WAND top-K Okapi BM25 pruning, and `MatchSingle`/`ScoreSingle` transient evaluation without building an index.
- **Multi-field & distributed search**: `MultiFieldIndex` maps field names via `vibekit/bytemap.Table[uint32]`. `Segment` ships immutable sealed term slices with sorted keys and `(DocID, length)` pairs; `ShardFanoutExecutor`, `GatherPool`, `GlobalStats`, and `DistributedTopKMerger` coordinate scatter-gather search.
- **Persistence formats**:
  - **Snapshot (`tinI`, v1)**: `MarshalSnapshot` / `UnmarshalSnapshot` encodes `nDocs`, `tokens`, `minDocLen`, prefix-coded dictionary (hashes recomputed on decode), per-doc metadata, open/sealed postings, and a trailing Castagnoli CRC-32C.
  - **Streaming sealed (`tinF`)**: `WriteSealedStream` / `WriteLayeredStream` / `OpenSealedAt` reads only the fixed footer, pointer-free term directory, and doc-length table into RAM. Posting blocks are fetched on demand via `io.ReaderAt`; Block-Max WAND checks `(maxTF, minDocLen)` before issuing `ReadAt`. Full-file and per-block CRC-32C checksums protect integrity. `Layered` combines a sealed base, `Tombstones`, and a mutable delta index without materializing either layer.
- **Off-heap scratch (`vibemem.TieredSlab`)**: stream I/O and pooled `SealedReadScratch` buffers `>= 64 KiB` lease from a shared two-tier slab (32 × 64 KiB + 8 × 256 KiB), spilling larger requests to anonymous mmap and falling back cleanly to pooled heap buffers if tiers are exhausted.

## `pgfts` — PostgreSQL Text Search & BP128 BM25

- **Document & query model**: `TSVector` stores sorted `LexemeEntry` items with packed `PosEntry` (position + `Weight` A–D). `TSQuery` stores prefix-order `QueryNode` trees supporting `OpLexeme`, phrase (`<->`), boolean (`&`, `|`, `!`), and prefix matching.
- **Text search configs**: `ConfigSimple`, `ConfigEnglish` (Porter stemmer + English stopwords), and `ConfigPortuguese` (shares `tin`'s unaccent, stopword, and stemmer tables so stems and positions agree).
- **Evaluation & ranking**: `Match`, `Rank` (`ts_rank`), `RankCD` (`ts_rank_cd` cover density), and `HeadlineAppendInto` / `ts_headline` operate directly on caller-owned buffers with 0 steady-state allocations.
- **TIN bridge**: `CompileToTINQLInto` translates a `TSQuery` into TINQL for a matching `tin.Analyzer`, returning an `exact` boolean indicating whether candidate results require re-verification with `Match` (e.g., weight restrictions).
- **Immutable BP128 index (`PGB1`)**: `BP128Index` is a pointer-free (`noscan`) inverted index storing 128-doc BP128 bit-packed blocks (delta-1 docIDs and `tf-1` frequencies at exact minimum bit width `[0..32]`, 0 bytes when all `tf == 1`). Dictionary terms live in `vibekit/bytemap.OrderedSlab`. Header and payload are CRC-32C protected.
- **Block-Max WAND & delta overlay**: `BP128BMWIndex` adds quantized `uint8` block upper bounds for disjunctive (`BMWModeOR`) and conjunctive (`BMWModeAND`) exact BM25 top-K scoring. `BP128DeltaOverlay` supports live mutations and `MergeBP128DeltaReuse` compacts base + delta without full re-indexing.

## `trgm` — Trigram Similarity & Substring Index

- **Extraction & normalization**: `ExtractInto` / `ExtractWithOptionsInto` extract packed `uint32` trigrams matching PostgreSQL `pg_trgm` padding and optional case-sensitivity or Latin/Portuguese unaccenting. `ExtractPatternTrigramsInto` extracts mandatory trigrams for `LIKE`/`ILIKE` queries, and `MatchLikePattern` verifies candidates exactly.
- **Postings layout**: sorted `uint32` document slots stored per trigram in 128-doc BP128 blocks (`bp128Block`: `firstSlot`, `maxSlot`, `offset`, `bitWidth` in `0..32`) plus a `<128`-doc delta-varint tail. `internal/idxutil.FlatMap` maps external `uint64` docIDs to slots and `internal/idxutil.TermMap` maps trigram keys to posting lists without GC pointer scanning.
- **Query execution**: `SearchSubstringInto` performs exact candidate lookup using rarest-first intersection; `SearchSimilarInto` (`%`) applies exact length-bound pruning and T-occurrence WAND accumulation; `SearchTopKInto` (`<->`) uses progressive rarest-first accumulation with dynamic lower-bound tightening. All three execute at 0 B/op, 0 allocs/op on warm `SearchScratch`.
- **Persistence (`.vtrgm`, v1)**: 64-byte header (`VTRGM001` magic, flags, header CRC-32C), streaming body checksummed via `internal/indexio.Reader`, and 24-byte footer (`VTRGMEND` magic, body CRC-32C). `Save` writes atomically via `internal/idxutil/indexfile.Format` (temp file, `chmod 0600`, flush, fsync, close, rename, dir fsync).

## Go 1.27 SIMD & Bit-Identical Fallbacks

All SIMD kernels use build tag `go1.27 && !go1.28 && goexperiment.simd && (amd64 || arm64)` with `simd/archsimd`. On `amd64`, AVX2 availability is checked at `init()` so binaries built with `GOAMD64=v1` remain safe on older CPUs. On `arm64`, NEON is baseline.

| Package | File(s) | Kernel | Fallback Guarantee |
| :--- | :--- | :--- | :--- |
| `tin` | `fold_wide.go`, `fold_enable_*.go` | 32 B/iter ASCII case fold (`Uint8x16`) | Exact byte parity with scalar fold |
| `tin` | `bm25_wide.go`, `bm25_wide_amd64.go` | 8-lane FP64 BM25 (`Float64x2` / `Float64x4`) | Bit-identical op order (separate `Mul`/`Add`, no FMA) |
| `tin` | `postings_decode_wide.go` | Wide posting block unpack | Scalar `postings_decode_nosimd.go` |
| `pgfts` | `bm25_bp128_amd64.go`, `bm25_bp128_arm64.go` | Fast BP128 unpack for widths 0, 8, 16, 32 | Bit-identical to `bp128Unpack128Scalar` |
| `trgm` | `simd_amd64.go`, `simd_arm64.go` | SIMD sorted `uint32` intersection & BP128 decode | Exact parity with `simd_generic.go` |

## Concurrency Rules

- **`tin.Index`**: safe for concurrent use (`sync.RWMutex`). Readers (`Match`, `Score`, `ParseTINQL`) hold the shared read lock and borrow pooled per-query scratch (`internal/pool.Pool`) so read throughput scales across cores.
- **`tin.SealedReader`**: immutable after `OpenSealedAt`; safe for concurrent read calls with caller-owned or pooled `SealedReadScratch`.
- **`pgfts.TSVector`, `TSQuery`, `BP128Index`, `BP128BMWIndex`**: immutable after construction; `Match`, `Rank`, `RankCD`, and BMW search are safe for concurrent reads when each goroutine owns its scratch buffer.
- **`trgm.TrigramIndex`**: `SearchScratch` and `WordScratch` are per-goroutine caller-owned buffers; synchronize concurrent mutations (`Insert`/`Update`/`Delete`/`Compact`) with reads externally or via the caller's lock.
- **`internal/idxutil`**: `IDMap`, `FlatMap`, and `TermMap` are not thread-safe; callers own synchronization. Do not copy populated tables.
