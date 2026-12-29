# Architecture

`vibetin` provides five focused, zero-CGO search and inverted-index packages built on `github.com/thesyncim/vibekit` (`bytemap`, `cores`, `crc32c`, `filterset`, `flatmap`, `bufpoison`, `orderedkey`), `github.com/thesyncim/vibemem` (`TieredSlab`, `SlabLease`, `memlife`), and `github.com/thesyncim/vibecodec/bp128`.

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

## `termleaf` — Exact-Term Inverted-Index Leaf Codecs (`VJTL` / `VJDS`)

- **Zero `unsafe`, zero CGO, storage-independent**: encodes and validates immutable exact-term inverted-index leaves independent of physical page managers, WALs, or filesystems.
- **Canonical compound term keys (`key.go`, `key_hash.go`)**: built on `github.com/thesyncim/vibekit/orderedkey` for up to `MaxComponents = 8` ascending scalar JSON components (`null`, `bool`, `number`, `string`), with prefix lower/upper bound helpers, full canonicality validation, and a register-passing SipHash-1-3 keyed routing fingerprint (`KeyHashBytes`, `RouteHash`).
- **Deterministic content-defined leaf cutting (`cutter.go`)**: partitions sorted term streams purely as a function of content (never mutation history) via three rules: SipHash run boundaries (`CutThreshold = 256 / 65536`), absolute giant-term tile stripes (`StripeTiles = 2048`), and greedy byte-budget hard caps using an upper-bound size estimator.
- **General `VJTL` leaf format (`leaf.go`, `bp128.go`)**: restart-key prefix compression (`RestartInterval = 8`), open-addressed SipHash equality table, Castagnoli CRC-32C integrity checksum, direct-block encodings (`Direct1`, `DirectN`, `Direct1Contiguous`, `DirectN1Contiguous`, `DirectN2Contiguous`, `DirectN1SameChunk`, `Direct1SameRow`, `DirectN1SameMask`), BP128 bit-packed non-contiguous `Direct1BP128` / `DirectN1BP128` posting blocks (via `github.com/thesyncim/vibecodec/bp128` + `memlife` pooled scratch, with fail-closed canonicality enforcement rejecting uvarint fallbacks when BP128 is smaller), global direct blocks, `RangeBounds`/`VisitRangeMasks`/`AppendKeyAt`/`AggregateIterator.Seek`/`ForEachBP128`/`OpenBuilt`, and dictionary deduplication for repeated adaptive payloads (`> InlineBytes`). Safe `OneMaskWordsInto` decodes unaligned little-endian slices without `unsafe`.
- **Dense `VJDS` leaf format (`dense.go`)**: compact layout for fixed-width single-row chunk-0 terms using shared prefix/tail stripping, sequential/bitmap/alphabet-compressed lookup, and implicit, byte, uint16, packed (9–15 bit), or block-coded offsets.
- **Pluggable adaptive tile postings (`adaptive.go`)**: direct chunk-0 and dense leaves require no external codec. Multi-mask adaptive `VJTP` tile postings integrate through the optional `AdaptiveCodec` interface (`AppendWithCodec`, `OpenWithCodec`, `Builder.SetAdaptiveCodec`), mirroring `github.com/thesyncim/vibecodec/termposting.Posting` without duplicating it or introducing circular module dependencies.

## `exacttrie` — Static Prefix Trie, RFC 6901 Extractor & Posting Ordering

- **Zero `unsafe`, zero CGO, storage-independent**: compiles all exact index specs of a table (up to `MaxCols = 64` unique leaf paths, `MaxIndexColumns = 8` components per index, `MaxDepth = 32` nesting) into a contiguous pointer-free flat prefix trie (with FNV-1a open-addressed hash lookup on fanout ≥ 4 and a 64-bit length mask) plus a shared-prefix canonical-term DAG.
- **Zero-copy JSON extraction (`extract.go`, `jsonscan.go`)**: single recursive pass supporting nested paths, RFC 6901 `~0`/`~1` escapes, empty-string key `"/"`, JSON-escaped object keys (including UTF-16 surrogate pairs), and canonical array indices using 8-byte SWAR plain-ASCII scanning (`encoding/binary`, zero `unsafe`). Returns borrowed `[]byte` slices with `0 B/op, 0 allocs/op` warm.
- **Shared-prefix DAG term encoding & typed-column fast path (`term.go`)**: memoizes component encodings (`vibekit/orderedkey`) and shared DAG prefixes into `termleaf.MaxKeyBytes`-bounded canonical keys. Unshared terminal DAG nodes materialize straight into `termOut`. `PlanMutationInto` skips untouched indexes via `(changedMask & colMask) == 0`; `EncodeFromTypedColumnsInto` bypasses JSON parsing completely on flat-only plans (`IsFlatOnly()`), failing closed on NaN/Inf, invalid UTF-8, or unknown scalar kinds.
- **Parallel bucket ordering & run cutting (`order.go`)**: `BucketScratch` coalesces `(key, slot)` postings across 4 × 64-slot quadrants with shared key storage. `OrderBuckets` partitions sorted buckets across `vibekit/cores` workers using sample-based range bounds and big-endian prefix-stripped 8-byte sort keys. `Range.EachRun` emits deterministic `termleaf.RunCut` runs ready for `termleaf.CutLeaves`; `ValidateUnique` enforces SQL NULL-permitting uniqueness using `termleaf.KeyArity`.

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
- **`termleaf.View`**: immutable after `Open` / `OpenWithCodec`; safe for concurrent read calls across goroutines (the retained `LiveLookup` and optional `AdaptiveCodec` must remain valid and safe for concurrent reads). `termleaf.Builder` is single-goroutine reusable workspace scratch.
- **`exacttrie.Plan`**: immutable after `Compile`; safe for concurrent reads/extractions/encodings across goroutines when each caller owns its `ExtractScratch` or `TermScratch`. `exacttrie.BucketScratch` is single-goroutine reusable scratch. `exacttrie.Order` is read-only after `OrderBuckets`.
