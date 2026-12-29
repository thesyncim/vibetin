package termleaf

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
)

const (
	// TileChunks and TileRows define the stable universe of one independently
	// replaceable posting tile (64 x 64-row chunks = 4,096 rows; dense = 512 B).
	TileChunks = 64
	TileRows   = TileChunks * 64

	// InlineBytes is the maximum encoded adaptive payload owned directly by a
	// leaf record.
	InlineBytes     = 24
	DenseBytes      = TileRows / 8
	MaxPayloadBytes = DenseBytes

	// InlineHeaderBytes and ManifestEntryBytes are packed-format accounting
	// constants matching the canonical 4,096-row tile posting format.
	InlineHeaderBytes  = 8
	ManifestEntryBytes = 28

	// DevelopmentFormatVersion is the wire format version byte written in
	// canonical term keys and VJTL/VJDS leaf headers.
	DevelopmentFormatVersion = byte(0)

	// DefaultPageHeaderSize and DefaultPageTrailerSize match VibeDB's standard
	// 64-byte page header + 8-byte CRC trailer envelope for default budget
	// helpers.
	DefaultPageHeaderSize  = 64
	DefaultPageTrailerSize = 8

	componentDomain = "VJTP\x00"
)

// PostingCodec identifies the physical encoding of an adaptive 4,096-row tile
// posting (matching github.com/thesyncim/vibecodec/termposting.Codec).
type PostingCodec uint8

const (
	CodecEmpty PostingCodec = iota
	CodecAllLive
	CodecDense
	CodecRuns
	CodecSparseMasks
	CodecSparseRows
)

// PostingPlacement reports whether a Posting carries its payload inline or
// references an external content-addressed component.
type PostingPlacement uint8

const (
	PlacementInline PostingPlacement = iota
	PlacementManifest
)

// ComponentID is a deterministic 128-bit SHA-256 content identity for an
// external tile posting component.
type ComponentID [16]byte

// Posting is the compact tile-posting descriptor carried by LeafPosting. Its
// layout mirrors github.com/thesyncim/vibecodec/termposting.Posting so callers
// can adapt external tile codecs with zero duplication.
type Posting struct {
	TileID       uint32
	Rows         uint16
	EncodedBytes uint16
	Codec        PostingCodec
	Placement    PostingPlacement
	Inline       [InlineBytes]byte
	ComponentID  ComponentID
}

// Mask is one non-empty 64-row chunk relative to a 4,096-row posting tile.
type Mask struct {
	Chunk uint8
	Bits  uint64
}

// AdaptiveIterator streams ordered non-empty 64-row masks from a validated
// adaptive tile posting.
type AdaptiveIterator interface {
	Next() (Mask, bool)
}

// AdaptiveCodec validates and decodes adaptive tile postings (for example, an
// adapter over github.com/thesyncim/vibecodec/termposting). Direct chunk-0 and
// dense leaf encodings never call AdaptiveCodec.
type AdaptiveCodec interface {
	// DecodeMasks validates posting (and component bytes when Placement is
	// PlacementManifest) against live and writes the expanded 64-chunk mask
	// array into dst.
	DecodeMasks(posting Posting, component []byte, live *[TileChunks]uint64, dst *[TileChunks]uint64) error

	// Open validates posting (and component) against live and returns an
	// iterator yielding ordered non-empty 64-row masks.
	Open(posting Posting, component []byte, live *[TileChunks]uint64) (AdaptiveIterator, error)
}

var (
	// ErrInvalidWrite reports invalid builder or cutter inputs.
	ErrInvalidWrite = errors.New("termleaf: invalid write")

	// ErrAdaptiveCodecRequired reports an adaptive tile posting encountered
	// without a configured AdaptiveCodec.
	ErrAdaptiveCodecRequired = errors.New("termleaf: adaptive codec required")
)

func computeComponentID(codec PostingCodec, rows uint16, payload []byte) ComponentID {
	const headerBytes = len(componentDomain) + 1 + 2 + 2
	var material [headerBytes + MaxPayloadBytes]byte
	copy(material[:], componentDomain)
	offset := len(componentDomain)
	material[offset] = byte(codec)
	binary.LittleEndian.PutUint16(material[offset+1:offset+3], rows)
	binary.LittleEndian.PutUint16(material[offset+3:offset+5], uint16(len(payload)))
	copy(material[headerBytes:], payload)
	sum := sha256.Sum256(material[:headerBytes+len(payload)])
	var id ComponentID
	copy(id[:], sum[:len(id)])
	return id
}

func canonicalPostingUvarint(src []byte) (uint64, int) {
	if len(src) == 0 {
		return 0, 0
	}
	if src[0] < 0x80 {
		return uint64(src[0]), 1
	}
	value, n := binary.Uvarint(src)
	if n <= 0 || n != uvarintBytes(value) {
		return 0, 0
	}
	return value, n
}

func trustedPostingUvarint(src []byte) (uint64, int) {
	if src[0] < 0x80 {
		return uint64(src[0]), 1
	}
	return binary.Uvarint(src)
}
