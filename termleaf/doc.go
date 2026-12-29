// Package termleaf implements storage-independent exact-term inverted-index
// leaf codecs (`VJTL` and `VJDS`), canonical ascending scalar compound term
// keys, SipHash-1-3 route hashing, and deterministic content-defined leaf
// cutting.
//
// All code in this package is pure Go with zero CGO and zero unsafe usage.
//
// # Formats
//
//   - VJTL: prefix-compressed restart-key leaves (restart interval 8) with an
//     open-addressed SipHash equality table, adaptive direct-block encodings
//     for 1- and 2-mask / contiguous / same-chunk / same-row / same-mask tile
//     postings, BP128 bit-packed non-contiguous Direct1 and DirectN(count=1)
//     posting blocks (via github.com/thesyncim/vibecodec/bp128) with
//     fail-closed canonicality validation, optional dictionary deduplication
//     for repeated adaptive payloads, and a Castagnoli CRC-32C integrity
//     checksum.
//   - VJDS: compact dense leaves for fixed-width single-row chunk-0 terms with
//     prefix/tail stripping, sequential/bitmap/alphabet-compressed lookup, and
//     implicit/byte/uint16/packed/block-coded offsets.
//
// # Adaptive Tile Postings
//
// Direct and dense chunk-0 postings work out of the box with zero external
// codec configuration. Adaptive multi-mask tile postings (such as the 6-codec
// VJTP format in github.com/thesyncim/vibecodec/termposting) integrate through
// the optional [AdaptiveCodec] interface via [OpenWithCodec] and
// [Builder.SetAdaptiveCodec], avoiding circular module dependencies and codec
// duplication.
package termleaf
