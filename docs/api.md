# API Reference

Full godoc is available locally with `go doc ./tin`, `go doc ./pgfts`, `go doc ./trgm`, `go doc ./termleaf`, and `go doc ./exacttrie`.

## `github.com/thesyncim/vibetin/tin`

### Index & Lifecycle
- `NewIndex() *Index`, `NewIndexWithAnalyzer(a Analyzer) *Index`
- `(ix *Index) Add(id DocID, text string)`, `AddBytes(id DocID, text []byte)`, `Remove(id DocID) bool`, `Seal()`, `Clone() *Index`, `Docs() int`, `Analyzer() Analyzer`
- `AppendLiveDocIDs(dst []DocID) []DocID`, `ForEachLiveDocID(fn func(DocID) bool)`
- `MarshalSnapshot() ([]byte, error)`, `UnmarshalSnapshot(b []byte) (*Index, error)`
- `ExportSegment() *Segment`, `OpenSegment(seg *Segment) (*Index, error)`, `UnmarshalSegment(b []byte) (*Segment, error)`

### Querying, Scoring & Highlighting
- `(ix *Index) ParseTINQL(input string) (Query, error)`, `ParseTINQLWithOverlay(input string, extra *Index) (Query, error)`, `ParseNaturalQuery(text string) Query`
- `(ix *Index) Match(q Query, out []DocID) []DocID`
- `(ix *Index) Score(q Query, topK int, out []Scored) []Scored`
- `(ix *Index) ScoreFiltered(q Query, topK int, fs *filterset.FilterSet, out []Scored) []Scored`
- `(ix *Index) ScoreFilteredInto(...) ([]Scored, error)`, `ScoreFilteredWithResolver(...) ([]Scored, error)`
- `(ix *Index) ScorePinned(q Query, topK int, out []Scored, gs *SegGlobals) ([]Scored, bool)`, `ScorePinnedFull(...)`
- `(ix *Index) RefreshScoreStats(q Query, st *ScoreStats) *ScoreStats`
- Transient single-document helpers: `MatchSingle`, `MatchSingleBytes`, `ScoreSingle`, `ScoreSingleBytes`
- Tokenization & highlighting: `FoldTerm`, `FoldTermWithAnalyzer`, `UnaccentInto`, `StemInto`, `IsPortugueseStopword`, `Highlight`, `ExtractSnippets`

### Streaming Sealed & Layered Storage
- `WriteSealedStream(ix *Index, w io.Writer) (int64, error)`
- `WriteLayeredStream(l *Layered, remap func(DocID) DocID, w io.Writer) (int64, error)`
- `OpenSealedAt(r io.ReaderAt, size int64) (*SealedReader, error)`
- `OpenSealedAtWithOptions(r io.ReaderAt, size int64, opts OpenSealedOptions) (*SealedReader, error)`
- `NewLayered(base *SealedReader) *Layered`, `TombstoneLayers(dead *Tombstones, layers []*Layered, ord DocID)`

### Multi-Field & Distributed Search
- `NewMultiFieldIndex(fields ...FieldSpec) (*MultiFieldIndex, error)`
- `NewGatherPool(n int) *GatherPool`, `NewShardFanoutExecutor(shards []*Index, workers int) *ShardFanoutExecutor`
- `CollectShardStats`, `CollectShardStatsFromSealed`, `MergeGlobalStats`, `SearchShardWithGlobalStats`
- `ScoreSegmented`, `ScoreSegmentedFull`, `ScoreSegmentedPool`, `ScoreSegmentedFullPool`, `ScoreGathered`, `MatchGathered`, `MatchGatheredQueries`, `RefreshSegmentedStats`

## `github.com/thesyncim/vibetin/pgfts`

### Configs & Analysis
- `Config`: `ConfigSimple`, `ConfigEnglish`, `ConfigPortuguese`, `ParseConfig(name string) (Config, error)`, `(c Config) TINAnalyzer() tin.Analyzer`
- `IsEnglishStopword(foldedWord []byte) bool`, `IsStopword(cfg Config, foldedWord []byte) bool`
- `Weight`: `WeightD`, `WeightC`, `WeightB`, `WeightA`, `ParseWeight(b byte) (Weight, error)`, `MakePosEntry(pos uint16, w Weight) PosEntry`

### `TSVector` & `TSQuery`
- `ToTSVectorInto(dst *TSVector, cfg Config, text string) *TSVector`, `ToTSVectorBytesInto(dst *TSVector, cfg Config, text []byte) *TSVector`
- `ParseTSVectorInto(dst *TSVector, pgText string) error`, `(v *TSVector) String() string`
- `ConcatInto`, `SetWeightInto`, `StripInto`
- `ParseTSQueryInto(dst *TSQuery, expr string) error`, `ToTSQueryInto(dst *TSQuery, cfg Config, expr string) error`
- `PlainToTSQueryInto`, `PhraseToTSQueryInto`, `WebsearchToTSQueryInto`
- `CompileToTINQLInto` (translates `TSQuery` to TINQL for a matching `tin.Analyzer`)

### Match, Ranking & Headlines
- `Match(v *TSVector, q *TSQuery) bool`
- `Rank(v *TSVector, q *TSQuery, weights [4]float32, norm uint32) float32`
- `RankCD(v *TSVector, q *TSQuery, weights [4]float32, norm uint32) float32`
- `DefaultHeadlineOptions() HeadlineOptions`, `ParseHeadlineOptions(optStr string) (HeadlineOptions, error)`
- `HeadlineAppendInto(dst []byte, cfg Config, doc string, q *TSQuery, opts HeadlineOptions) []byte`

### BP128 Index, BMW WAND & Delta Overlay
- `NewBP128Builder(cfg Config) *BP128Builder`, `UnmarshalBP128Index(src []byte) (*BP128Index, error)`
- `BuildBP128BMW(idx *BP128Index) *BP128BMWIndex`, `BMWModeOR`, `BMWModeAND`, `BMWStats`
- `SupportsExactBP128Query(q *TSQuery) bool`
- `NewBP128DeltaOverlay(baseDocs int) *BP128DeltaOverlay`, `MergeBP128DeltaReuse(...) (*BP128Index, *BP128BMWIndex)`
- `SearchBM25ExactWithDeltaInto(...) ([]BM25Hit, bool, error)`

## `github.com/thesyncim/vibetin/trgm`

### Index & Lifecycle
- `New(cfg Config) *TrigramIndex` (`Config{CaseSensitive, Unaccent}`)
- `(idx *TrigramIndex) Insert(docID uint64, text string)`, `Update(docID uint64, text string)`, `Delete(docID uint64) bool`, `Compact()`, `Len() int`, `Stats() Stats`, `Config() Config`
- Persistence: `Save(path string) error`, `Open(path string) (*TrigramIndex, error)`, `WriteTo(w io.Writer) (int64, error)`, `ReadFrom(r io.Reader) (*TrigramIndex, error)`, `Verify(path string) error`, `VerifyReader(r io.Reader, expectedSize int64) error`

### Search (0-alloc with warm `SearchScratch`)
- `NewSearchScratch() *SearchScratch`
- `(idx *TrigramIndex) SearchSubstringInto(pattern string, caseInsensitive bool, filter func(uint64) bool, scratch *SearchScratch) []uint64`
- `(idx *TrigramIndex) SearchSimilarInto(query string, threshold float32, filter func(uint64) bool, scratch *SearchScratch) []Hit`
- `(idx *TrigramIndex) SearchTopKInto(query string, k int, filter func(uint64) bool, scratch *SearchScratch) []Hit`

### Extraction, Similarity & Codecs
- `PackTrigram(r0, r1, r2 rune) uint32`
- `Extract`, `ExtractInto`, `ExtractWithOptionsInto`, `ExtractPatternTrigramsInto`, `ExtractPatternTrigramsWithOptionsInto`
- `MatchLikePattern(text, pattern string, caseInsensitive, unaccent bool) bool`
- `Similarity`, `TextSimilarity`, `WordSimilarity`, `WordSimilarityWithOptions`, `StrictWordSimilarity`, `StrictWordSimilarityWithOptions`
- `IntersectSortedUint32Count(a, b []uint32) int`, `IntersectSortedUint32Into(dst, a, b []uint32) []uint32`
- `EncodeTrigramsInto`, `DecodeTrigramsInto`, `EncodeBP128Block`, `DecodeBP128Block`, `EncodePostingDeltaVarint`, `DecodePostingDeltaVarint`

## `github.com/thesyncim/vibetin/termleaf`

### Leaf Encoding, Admission & Iteration
- `Append(dst []byte, storeID [16]byte, terms []Term) ([]byte, error)`
- `AppendWithCodec(dst []byte, storeID [16]byte, terms []Term, codec AdaptiveCodec) ([]byte, error)`
- `Open(encoded []byte, storeID [16]byte, live LiveLookup) (View, error)`
- `OpenWithCodec(encoded []byte, storeID [16]byte, live LiveLookup, codec AdaptiveCodec) (View, error)`
- `OpenBuilt(encoded []byte, storeID [16]byte, live LiveLookup) (View, error)`
- `OpenBuiltWithCodec(encoded []byte, storeID [16]byte, live LiveLookup, codec AdaptiveCodec) (View, error)`
- `Builder`: `SetAdaptiveCodec(codec AdaptiveCodec)`, `Append(dst, storeID, terms)`, `AppendReusing(spares, storeID, terms)`
- `View`: `WithLive`, `Len`, `PostingLen`, `DictionaryLen`, `EncodedBytes`, `FirstCanonical`, `FirstPostingTile`, `Lookup`, `LookupRecord`, `LookupDirectBlock`, `LookupGlobalMask`, `GlobalDirectBlock`, `Range`, `RangeBounds`, `AppendKeyAt`, `VisitRangeMasks`, `Ordered`
- `DirectBlockView`: `OneMaskBits`, `OneMaskWordsInto`, `OneMaskWordsCount`, `SingletonRun`, `SingletonRows`, `ForEachBP128`, `Iterator`
- Iterators: `Match`, `Iterator`, `PostingIterator`, `AggregateIterator` (`Next`, `Seek`), `PostingView`, `MaskIterator`, `DirectBlockIterator`

### Adaptive Tile Posting Interface
- `TileChunks` (`64`), `TileRows` (`4096`), `InlineBytes` (`24`), `DenseBytes` (`512`), `MaxPayloadBytes` (`512`)
- `PostingCodec`: `CodecEmpty`, `CodecAllLive`, `CodecDense`, `CodecRuns`, `CodecSparseMasks`, `CodecSparseRows`
- `PostingPlacement`: `PlacementInline`, `PlacementManifest`
- `ComponentID`, `Posting`, `Mask`, `AdaptiveIterator`, `AdaptiveCodec`, `ErrAdaptiveCodecRequired`

### Canonical Keys & Content-Defined Cutting
- `MaxComponents` (`8`), `MaxKeyBytes` (`4096`), `KeyKind`, `KeyDirection`, `Ascending`, `KeyComponent`, `KeyRecord`
- `KeyEncodedSize`, `AppendKey`, `AppendPrefixLower`, `AppendPrefixUpper`, `KeyContainsNull`, `KeyArity`, `ValidKey`, `RouteHash`, `KeyHashBytes`, `OpenKeyRecord`, `AdmittedKeyRecord`
- `CutThreshold` (`256`), `StripeTiles` (`2048`), `CutBudget`, `PackCutBudget`, `RunCut`, `CatalogRunCut`, `Stripe`
- `EstimatePostingBytes`, `EstimateTermBytes`, `EstimateChunk0TermBytes`, `IsGiant`, `CutLeaves`, `CutGiantTerm`

## `github.com/thesyncim/vibetin/exacttrie`

### Plan Compilation & RFC 6901 Parsing
- `MaxCols` (`64`), `MaxDepth` (`32`), `MaxIndexColumns` (`termleaf.MaxComponents`)
- `ErrInvalidSpec`, `ErrTooManyCols`, `ErrMalformedJSON`, `ErrTermTooLarge`
- `Compile(indexes [][]string) (*Plan, error)`, `ParseRFC6901Tokens(spec string) ([][]byte, error)`
- `Plan`: `IsFlatOnly`, `TopLevelColID`, `ColCount`, `IndexCount`, `DAGNodeCount`, `ColMask`, `Arity`

### Zero-Alloc Extraction & Shared-Prefix DAG Encoding
- `ExtractScratch`: `RawValue(col int) []byte`, `PresentMask() uint64`
- `(p *Plan) ExtractFieldsInto(raw []byte, sc *ExtractScratch) (uint64, error)`, `ComputeChangedMask(oldSc, newSc *ExtractScratch) uint64`
- `TypedKind`: `TypedNull`, `TypedBool`, `TypedInt64`, `TypedFloat64`, `TypedText`, `TypedBytes`; `TypedColumn`
- `TermScratch`: `ExtractScratch`, `ResetForPlan`, `SetPendingTyped`, `ClearPendingTyped`
- `(p *Plan) EncodeIndexTermInto`, `EncodeFromTypedColumnsInto`, `PlanMutationInto`, `DeriveLeafTermsInto`

### Bucket Coalescing, Parallel Ordering & Run Cutting
- `DefaultRangePostings`, `DefaultRangesPerWorker`, `ErrRangeOverflow`, `ErrDuplicateBucket`, `ErrMissingLiveTile`, `ErrInvalidTerm`, `ErrDuplicateTerm`
- `Posting`, `Bucket` (`Key`, `TermRows`, `Walk`), `TermWalk` (`Next`, `Key`, `Masks`, `Rows`), `BucketScratch` (`Reset`, `Add`, `Build`)
- `Item`, `Range` (`Key`, `TermEnd`, `EachRun`), `TermRun`
- `Order`, `OrderBuckets`, `OrderBucketsWithWorkers`, `(o *Order) ValidateUnique`, `ValidateUniqueWithWorkers`, `FindOwner`
- `EachInParallel(workers, count int, do func(worker, i int) error) error`
