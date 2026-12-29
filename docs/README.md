# Documentation

- [Architecture](architecture.md) — `tin` inverted index, BP128 postings, on-disk formats, `pgfts` `tsvector`/`tsquery`/ranking, `trgm` trigram similarity, `termleaf` exact-term leaf codecs, `exacttrie` prefix-trie/DAG extraction and ordering, Go 1.27 SIMD kernels, zero-alloc design, and concurrency rules.
- [API Reference](api.md) — exported types, constructors, functions, and methods across `tin`, `pgfts`, `trgm`, `termleaf`, and `exacttrie`.
- [Testing & Verification](testing.md) — unit tests, `-race`, `GOEXPERIMENT=simd`, fuzz smoke targets, benchmarks, and cross-compilation matrix.
