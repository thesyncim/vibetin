# Testing & Verification

All checks run with the standard Go build cache (`go env GOCACHE`) and require zero CGO (`CGO_ENABLED=0`).

## Unit, Example & Race Tests

```bash
go vet ./...
go test -race -count=1 ./...
GOEXPERIMENT=simd go test -count=1 ./...
```

Runnable doc examples live in:
- [`tin/example_test.go`](../tin/example_test.go) — `ExampleIndex_Score`, `ExampleWriteSealedStream`
- [`pgfts/example_test.go`](../pgfts/example_test.go) — `ExampleMatch`
- [`trgm/example_test.go`](../trgm/example_test.go) — `ExampleTrigramIndex_SearchTopKInto`
- [`termleaf/example_test.go`](../termleaf/example_test.go) — `Example`, `ExampleCutLeaves`
- [`exacttrie/example_test.go`](../exacttrie/example_test.go) — `ExampleCompile`, `ExamplePlan_PlanMutationInto`, `ExampleOrderBuckets`

## Fuzz Smoke Targets

```bash
go test -run=^$ -fuzz=FuzzParseAndFold -fuzztime=2s ./tin
go test -run=^$ -fuzz=FuzzParseAndEval -fuzztime=2s ./pgfts
go test -run=^$ -fuzz=FuzzExtractAndCodec -fuzztime=2s ./trgm
go test -run=^$ -fuzz=FuzzOpenLeaf -fuzztime=2s ./termleaf
go test -run=^$ -fuzz=FuzzBP128 -fuzztime=2s ./termleaf
go test -run=^$ -fuzz=FuzzExtractAndEncode -fuzztime=2s ./exacttrie
```

## Benchmarks

```bash
GOEXPERIMENT=simd go test -run=^$ -bench='^(BenchmarkFoldASCIIWide|BenchmarkScan|BenchmarkBM25Wide|BenchmarkWandTopKSOTA|BenchmarkScoreTopKUniformSealed|BenchmarkSealedStreamTopK)$' -benchmem -benchtime=500ms ./tin
GOEXPERIMENT=simd go test -run=^$ -bench='^(BenchmarkToTSVectorIntoEnglish|BenchmarkToTSVectorIntoPortuguese|BenchmarkParseTSQueryInto|BenchmarkMatchBoolean|BenchmarkRank|BenchmarkRankCD|BenchmarkBP128Unpack128)$' -benchmem -benchtime=500ms ./pgfts
GOEXPERIMENT=simd go test -run=^$ -bench='^(BenchmarkSIMDIntersect|BenchmarkBP128Decode|BenchmarkExtractAndSimilarity)$' -benchmem -benchtime=500ms ./trgm
GOEXPERIMENT=simd go test -run=^$ -bench='BenchmarkIndexTermLeafHotEquality/term-leaf/|BenchmarkIndexTermLeafBytes/' -benchmem -benchtime=250ms ./termleaf
GOEXPERIMENT=simd go test -run=^$ -bench='^BenchmarkPlanTrieDAG' -benchmem -benchtime=250ms ./exacttrie
```

## Cross-Compilation Matrix

Matches [`.github/workflows/ci.yml`](../.github/workflows/ci.yml):

```bash
GOOS=linux GOARCH=amd64 GOEXPERIMENT=simd go build ./...
GOOS=linux GOARCH=arm64 go build ./...
GOOS=linux GOARCH=386 go build ./...
GOOS=windows GOARCH=386 go build ./...
GOOS=windows GOARCH=amd64 go build ./...
```

## CI

GitHub Actions (`.github/workflows/ci.yml`) runs `go vet`, `go test -race -count=1 ./...`, `GOEXPERIMENT=simd go test -count=1 ./...`, the three fuzz smoke targets (`-fuzztime=2s`), and the five-target cross-build matrix on every push to `main`, every `v*` tag, and every pull request.
