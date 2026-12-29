package termleaf

import (
	"bytes"

	"github.com/thesyncim/vibekit/orderedkey"
)

const (
	// MaxComponents matches the table's bounded compound-index
	// width. Keeping the bound here lets storage reject an untrusted tuple
	// without importing the owning store package and creating a package cycle.
	MaxComponents = 8

	// MaxKeyBytes bounds the complete canonical tuple, including its
	// format byte and terminator. Terms above this limit remain eligible for a
	// residual document recheck instead of forcing an unbounded index key.
	MaxKeyBytes = 4096

	indexTermKeyVersion               = byte(DevelopmentFormatVersion)
	indexTermKeyTerminator            = byte(0)
	indexTermKeyPrefixUpperTerminator = byte(0xff)
)

// KeyKind is the JSON family carried by one canonical index component.
// Array and object are named so callers can translate their parser's kind
// without guessing, but AppendKey deliberately rejects both: exact
// index terms are scalar tuples.
type KeyKind uint8

const (
	KindInvalid KeyKind = iota
	KindNull
	KindBool
	KindNumber
	KindString
	KindArray
	KindObject
)

// KeyDirection is persisted as part of each ordered scalar component.
// Ascending is intentionally non-zero: callers must select it explicitly,
// rather than accidentally turning a zero-valued schema field into durable
// ordering semantics. A future descending format can add another value.
type KeyDirection uint8

const (
	Ascending KeyDirection = 1
)

// KeyComponent is one exact JSON scalar in a compound index term. JSON
// is the complete raw scalar spelling: "null", "true"/"false", a JSON number,
// or a quoted JSON string. Strings are decoded while encoding, and numbers are
// normalized by semantic decimal value, so equivalent JSON spellings produce
// one canonical key.
type KeyComponent struct {
	Kind      KeyKind
	Direction KeyDirection
	JSON      []byte
}

// KeyEncodedSize reports the exact byte length AppendKey
// would append while applying the same scalar, direction, and total-key
// validation. It materializes no canonical term, allowing bounded consumers to
// decline an oversized key before granting an append room to grow.
func KeyEncodedSize(components []KeyComponent) (int, bool) {
	if len(components) == 0 || len(components) > MaxComponents {
		return 0, false
	}
	size := 2 // format byte plus tuple terminator
	for _, component := range components {
		if component.Direction != Ascending ||
			len(component.JSON) == 0 ||
			len(component.JSON) > MaxKeyBytes {
			return 0, false
		}
		componentBytes := 0
		valid := false
		switch component.Kind {
		case KindNull:
			valid = bytes.Equal(component.JSON, []byte("null"))
			componentBytes = 1
		case KindBool:
			valid = bytes.Equal(component.JSON, []byte("false")) ||
				bytes.Equal(component.JSON, []byte("true"))
			componentBytes = 1
		case KindNumber:
			componentBytes, valid = orderedkey.NumberEncodedSize(component.JSON)
		case KindString:
			componentBytes, valid = orderedkey.JSONStringEncodedSize(component.JSON)
		default:
			return 0, false
		}
		if !valid || componentBytes > MaxKeyBytes-size {
			return 0, false
		}
		size += componentBytes
	}
	return size, true
}

func appendIndexTermPrefixBody(dst []byte, components []KeyComponent) ([]byte, bool) {
	original := dst
	if len(components) == 0 || len(components) > MaxComponents {
		return original, false
	}

	start := len(dst)
	dst = append(dst, indexTermKeyVersion)
	for _, component := range components {
		if component.Direction != Ascending ||
			len(component.JSON) == 0 ||
			len(component.JSON) > MaxKeyBytes {
			return original, false
		}

		var ok bool
		switch component.Kind {
		case KindNull:
			if !bytes.Equal(component.JSON, []byte("null")) {
				return original, false
			}
			dst, ok = orderedkey.AppendNull(dst, orderedkey.Ascending)
		case KindBool:
			switch {
			case bytes.Equal(component.JSON, []byte("false")):
				dst, ok = orderedkey.AppendBool(dst, false, orderedkey.Ascending)
			case bytes.Equal(component.JSON, []byte("true")):
				dst, ok = orderedkey.AppendBool(dst, true, orderedkey.Ascending)
			default:
				return original, false
			}
		case KindNumber:
			dst, ok = orderedkey.AppendNumber(dst, component.JSON, orderedkey.Ascending)
		case KindString:
			dst, ok = orderedkey.AppendJSONString(dst, component.JSON, orderedkey.Ascending)
		default:
			return original, false
		}
		if !ok || len(dst)-start >= MaxKeyBytes {
			return original, false
		}
	}
	return dst, true
}

// AppendKey appends one versioned, prefix-free canonical scalar tuple.
// Components use orderedkey's type order (null, false, true, number, string)
// and are concatenated in declared tuple order. The trailing byte makes a
// shorter tuple distinct from, and sort before, every tuple that extends it.
//
// False rejects an empty or over-wide tuple, a non-ascending component,
// malformed or mismatched JSON, a container, or an oversized canonical key.
// On failure the returned slice is exactly dst; no partial append is exposed.
func AppendKey(dst []byte, components []KeyComponent) ([]byte, bool) {
	original := dst
	start := len(dst)
	dst, ok := appendIndexTermPrefixBody(dst, components)
	if !ok {
		return original, false
	}
	dst = append(dst, indexTermKeyTerminator)
	if len(dst)-start > MaxKeyBytes {
		return original, false
	}
	return dst, true
}

// AppendPrefixLower appends the inclusive lower bound for every
// canonical tuple whose leading components equal components. Because every
// orderedkey component is prefix-free, the same bytes also act as the
// exclusive upper bound for a strict `<` comparison on the final component.
// On failure the returned slice is exactly dst; no partial append is exposed.
func AppendPrefixLower(dst []byte, components []KeyComponent) ([]byte, bool) {
	return appendIndexTermPrefixBody(dst, components)
}

// AppendPrefixUpper appends the exclusive upper bound for every
// canonical tuple whose leading components equal components. Ascending
// orderedkey component tags all have their high bit clear (< 0x80) and the
// tuple terminator is 0x00, so appending 0xff sorts strictly after every tuple
// with this prefix and strictly before every tuple with a greater prefix. The
// same bytes also act as the inclusive lower bound for a strict `>` comparison
// on the final component.
// On failure the returned slice is exactly dst; no partial append is exposed.
func AppendPrefixUpper(dst []byte, components []KeyComponent) ([]byte, bool) {
	original := dst
	start := len(dst)
	dst, ok := appendIndexTermPrefixBody(dst, components)
	if !ok {
		return original, false
	}
	dst = append(dst, indexTermKeyPrefixUpperTerminator)
	if len(dst)-start > MaxKeyBytes {
		return original, false
	}
	return dst, true
}

// KeyContainsNull reports whether a complete canonical ascending
// tuple contains a NULL component. The second result reports whether key is a
// valid tuple emitted by AppendKey. It performs no allocation.
func KeyContainsNull(key []byte) (bool, bool) {
	_, containsNull, valid := KeyArity(key)
	return containsNull, valid
}

// KeyArity is KeyContainsNull that also counts the tuple's components.
// orderedkey's ascending tags all have their high bit clear; descending tags
// have it set.
func KeyArity(key []byte) (count int, containsNull, valid bool) {
	// Most keys are short, and a stack array is cleared on every call.
	if len(key) <= 64 {
		var decoded, canonical [128]byte
		return keyArity(key, decoded[:0], canonical[:0])
	}
	return longKeyArity(key)
}

//go:noinline
func longKeyArity(key []byte) (count int, containsNull, valid bool) {
	var decoded [MaxKeyBytes + 32]byte
	var canonical [MaxKeyBytes]byte
	return keyArity(key, decoded[:0], canonical[:0])
}

func keyArity(key, decodedStorage, canonicalStorage []byte) (count int, containsNull, valid bool) {
	if len(key) < 3 || len(key) > MaxKeyBytes ||
		key[0] != indexTermKeyVersion ||
		key[len(key)-1] != indexTermKeyTerminator {
		return 0, false, false
	}
	body := key[1 : len(key)-1]
	for offset := 0; offset < len(body); {
		if body[offset]&0x80 != 0 || count == MaxComponents {
			return 0, false, false
		}
		component, decoded, next, err := orderedkey.DecodeComponent(
			decodedStorage, body, offset,
		)
		if err != nil || component.Descending || next <= offset {
			return 0, false, false
		}
		var canonical []byte
		var ok bool
		switch component.Kind {
		case orderedkey.KindNull:
			containsNull = true
			canonical, ok = orderedkey.AppendNull(canonicalStorage, orderedkey.Ascending)
		case orderedkey.KindBool:
			canonical, ok = orderedkey.AppendBool(canonicalStorage, component.Bool, orderedkey.Ascending)
		case orderedkey.KindNumber:
			canonical, ok = orderedkey.AppendNumber(
				canonicalStorage,
				decoded[component.PayloadStart:component.PayloadEnd],
				orderedkey.Ascending,
			)
		case orderedkey.KindString:
			canonical, ok = orderedkey.AppendString(
				canonicalStorage,
				decoded[component.PayloadStart:component.PayloadEnd],
				orderedkey.Ascending,
			)
		default:
			return 0, false, false
		}
		if !ok || !bytes.Equal(canonical, body[offset:next]) {
			return 0, false, false
		}
		offset = next
		count++
	}
	return count, containsNull, count != 0
}

// ValidKey reports whether key is one complete canonical ascending
// tuple emitted by AppendKey.
func ValidKey(key []byte) bool {
	_, valid := KeyContainsNull(key)
	return valid
}

// RouteHash returns the StoreID-keyed SipHash routing fingerprint of
// a canonical term. The hash selects candidates only; it is never identity.
func RouteHash(storeID [16]byte, canonical []byte) uint64 {
	return KeyHashBytes(storeID, canonical)
}

// KeyRecord pairs a routing fingerprint with the complete canonical
// identity bytes. Canonical borrows caller-owned immutable storage.
type KeyRecord struct {
	RouteHash uint64
	Canonical []byte
	// canonical tells the leaf builder that the bytes have been checked.
	canonical bool
}

// OpenKeyRecord validates canonical and builds its keyed route.
func OpenKeyRecord(storeID [16]byte, canonical []byte) (KeyRecord, bool) {
	if !ValidKey(canonical) {
		return KeyRecord{}, false
	}
	return KeyRecord{
		RouteHash: RouteHash(storeID, canonical),
		Canonical: canonical,
		canonical: true,
	}, true
}

// AdmittedKeyRecord is OpenKeyRecord for a key read from an opened leaf,
// which has been checked with its leaf. Decoding the key again would cost
// more than all else that a fold does with it.
func AdmittedKeyRecord(storeID [16]byte, canonical []byte) KeyRecord {
	return KeyRecord{
		RouteHash: RouteHash(storeID, canonical),
		Canonical: canonical,
		canonical: true,
	}
}

// SameIdentity uses RouteHash as a fast rejection and always compares the full
// canonical bytes before accepting a match. Equal SipHash values therefore
// cannot merge distinct terms.
func (record KeyRecord) SameIdentity(other KeyRecord) bool {
	return record.RouteHash == other.RouteHash &&
		bytes.Equal(record.Canonical, other.Canonical)
}

// Matches reports whether a routed candidate is this exact canonical term.
func (record KeyRecord) Matches(routeHash uint64, canonical []byte) bool {
	return record.RouteHash == routeHash &&
		bytes.Equal(record.Canonical, canonical)
}
