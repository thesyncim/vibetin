package exacttrie

import (
	"encoding/binary"
	"math/bits"
	"unicode/utf8"
)

const (
	swarLSB uint64 = 0x0101010101010101
	swarMSB uint64 = 0x8080808080808080
)

func swarFirstNonPlainQuotedASCII(w uint64) uint64 {
	x := w ^ ('"' * swarLSB)
	y := w ^ ('\\' * swarLSB)
	return (w |
		((w - 0x20*swarLSB) &^ w) |
		((x - swarLSB) &^ x) |
		((y - swarLSB) &^ y)) & swarMSB
}

// skipJSONWS advances pos past ASCII JSON whitespace bytes.
func skipJSONWS(raw []byte, pos int) int {
	if pos < len(raw) && raw[pos] > ' ' {
		return pos
	}
	for pos < len(raw) {
		switch raw[pos] {
		case ' ', '\t', '\r', '\n':
			pos++
		default:
			return pos
		}
	}
	return pos
}

// scanPlainASCIIString advances past a quoted printable-ASCII JSON string
// containing no escapes or control bytes using 8-byte SWAR scanning.
func scanPlainASCIIString(src []byte, pos int) (int, bool) {
	n := len(src)
	if pos >= n || src[pos] != '"' {
		return 0, false
	}
	i := pos + 1
	for i+8 <= n {
		if m := swarFirstNonPlainQuotedASCII(binary.LittleEndian.Uint64(src[i:])); m != 0 {
			at := i + (bits.TrailingZeros64(m) >> 3)
			if src[at] == '"' {
				return at + 1, true
			}
			return 0, false
		}
		i += 8
	}
	for i < n {
		b := src[i]
		if b == '"' {
			return i + 1, true
		}
		if b < 0x20 || b >= 0x80 || b == '\\' {
			return 0, false
		}
		i++
	}
	return 0, false
}

// scanJSONString scans a JSON string literal starting at src[pos] == '"' within
// src[:end]. Returns the index immediately after the closing quote, whether
// any backslash escape was encountered, and whether the string is well-formed.
func scanJSONString(src []byte, pos, end int, rejectControl bool) (next int, hasEsc, ok bool) {
	if pos >= end || src[pos] != '"' {
		return -1, false, false
	}
	pos++
	for pos < end {
		c := src[pos]
		if c == '"' {
			return pos + 1, hasEsc, true
		}
		if c == '\\' {
			hasEsc = true
			pos += 2
			if rejectControl && pos > end {
				return -1, true, false
			}
			continue
		}
		if rejectControl && c < 0x20 {
			return -1, hasEsc, false
		}
		pos++
	}
	return -1, hasEsc, false
}

func parseHex4(b []byte) (rune, bool) {
	if len(b) != 4 {
		return 0, false
	}
	var v rune
	for _, c := range b {
		v <<= 4
		switch {
		case c >= '0' && c <= '9':
			v |= rune(c - '0')
		case c >= 'a' && c <= 'f':
			v |= rune(c-'a') + 10
		case c >= 'A' && c <= 'F':
			v |= rune(c-'A') + 10
		default:
			return 0, false
		}
	}
	return v, true
}

// unescapeJSONStringInto decodes the body of a JSON string (without surrounding
// quotes) and appends the UTF-8 bytes onto dst. When rejectControl is true,
// unescaped bytes < 0x20 are rejected. Lone UTF-16 surrogates are rejected.
func unescapeJSONStringInto(inner, dst []byte, rejectControl bool) ([]byte, bool) {
	out := dst
	for i := 0; i < len(inner); i++ {
		c := inner[i]
		if rejectControl && c < 0x20 {
			return nil, false
		}
		if c != '\\' {
			out = append(out, c)
			continue
		}
		i++
		if i >= len(inner) {
			return nil, false
		}
		switch inner[i] {
		case '"', '\\', '/':
			out = append(out, inner[i])
		case 'b':
			out = append(out, '\b')
		case 'f':
			out = append(out, '\f')
		case 'n':
			out = append(out, '\n')
		case 'r':
			out = append(out, '\r')
		case 't':
			out = append(out, '\t')
		case 'u':
			if i+4 >= len(inner) {
				return nil, false
			}
			r1, ok := parseHex4(inner[i+1 : i+5])
			if !ok {
				return nil, false
			}
			i += 4
			if r1 >= 0xD800 && r1 <= 0xDBFF {
				if i+6 >= len(inner) || inner[i+1] != '\\' || inner[i+2] != 'u' {
					return nil, false
				}
				r2, ok := parseHex4(inner[i+3 : i+7])
				if !ok || r2 < 0xDC00 || r2 > 0xDFFF {
					return nil, false
				}
				i += 6
				r1 = 0x10000 + ((r1 - 0xD800) << 10) + (r2 - 0xDC00)
			} else if r1 >= 0xDC00 && r1 <= 0xDFFF {
				return nil, false
			}
			out = utf8.AppendRune(out, r1)
		default:
			return nil, false
		}
	}
	return out, true
}

func readJSONKey(raw []byte, pos int, keyBuf *[]byte) ([]byte, int, error) {
	if end, ok := scanPlainASCIIString(raw, pos); ok {
		return raw[pos+1 : end-1], end, nil
	}
	end, hasEsc, ok := scanJSONString(raw, pos, len(raw), true)
	if !ok {
		return nil, 0, ErrMalformedJSON
	}
	inner := raw[pos+1 : end-1]
	if !hasEsc {
		return inner, end, nil
	}
	out, ok := unescapeJSONStringInto(inner, (*keyBuf)[:0], true)
	if !ok {
		return nil, 0, ErrMalformedJSON
	}
	*keyBuf = out
	return out, end, nil
}

func skipJSONString(raw []byte, pos int) (int, error) {
	if end, ok := scanPlainASCIIString(raw, pos); ok {
		return end, nil
	}
	end, _, ok := scanJSONString(raw, pos, len(raw), true)
	if !ok {
		return 0, ErrMalformedJSON
	}
	return end, nil
}

func skipJSONValue(raw []byte, pos, depth int) (int, error) {
	if depth >= MaxDepth || pos >= len(raw) {
		return 0, ErrMalformedJSON
	}
	switch raw[pos] {
	case '"':
		return skipJSONString(raw, pos)
	case '{':
		pos++
		pos = skipJSONWS(raw, pos)
		if pos >= len(raw) {
			return 0, ErrMalformedJSON
		}
		if raw[pos] == '}' {
			return pos + 1, nil
		}
		for {
			if pos >= len(raw) || raw[pos] != '"' {
				return 0, ErrMalformedJSON
			}
			var err error
			pos, err = skipJSONString(raw, pos)
			if err != nil {
				return 0, err
			}
			pos = skipJSONWS(raw, pos)
			if pos >= len(raw) || raw[pos] != ':' {
				return 0, ErrMalformedJSON
			}
			pos = skipJSONWS(raw, pos+1)
			pos, err = skipJSONValue(raw, pos, depth+1)
			if err != nil {
				return 0, err
			}
			pos = skipJSONWS(raw, pos)
			if pos >= len(raw) {
				return 0, ErrMalformedJSON
			}
			if raw[pos] == ',' {
				pos = skipJSONWS(raw, pos+1)
				continue
			}
			if raw[pos] == '}' {
				return pos + 1, nil
			}
			return 0, ErrMalformedJSON
		}
	case '[':
		pos++
		pos = skipJSONWS(raw, pos)
		if pos >= len(raw) {
			return 0, ErrMalformedJSON
		}
		if raw[pos] == ']' {
			return pos + 1, nil
		}
		for {
			var err error
			pos, err = skipJSONValue(raw, pos, depth+1)
			if err != nil {
				return 0, err
			}
			pos = skipJSONWS(raw, pos)
			if pos >= len(raw) {
				return 0, ErrMalformedJSON
			}
			if raw[pos] == ',' {
				pos = skipJSONWS(raw, pos+1)
				continue
			}
			if raw[pos] == ']' {
				return pos + 1, nil
			}
			return 0, ErrMalformedJSON
		}
	case 't':
		if pos+4 <= len(raw) && string(raw[pos:pos+4]) == "true" {
			return pos + 4, nil
		}
		return 0, ErrMalformedJSON
	case 'f':
		if pos+5 <= len(raw) && string(raw[pos:pos+5]) == "false" {
			return pos + 5, nil
		}
		return 0, ErrMalformedJSON
	case 'n':
		if pos+4 <= len(raw) && string(raw[pos:pos+4]) == "null" {
			return pos + 4, nil
		}
		return 0, ErrMalformedJSON
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		if raw[pos] == '-' {
			pos++
			if pos >= len(raw) {
				return 0, ErrMalformedJSON
			}
		}
		switch {
		case raw[pos] == '0':
			pos++
		case raw[pos] >= '1' && raw[pos] <= '9':
			pos++
			for pos < len(raw) && raw[pos] >= '0' && raw[pos] <= '9' {
				pos++
			}
		default:
			return 0, ErrMalformedJSON
		}
		if pos < len(raw) && raw[pos] == '.' {
			pos++
			if pos >= len(raw) || raw[pos] < '0' || raw[pos] > '9' {
				return 0, ErrMalformedJSON
			}
			for pos < len(raw) && raw[pos] >= '0' && raw[pos] <= '9' {
				pos++
			}
		}
		if pos < len(raw) && (raw[pos] == 'e' || raw[pos] == 'E') {
			pos++
			if pos < len(raw) && (raw[pos] == '+' || raw[pos] == '-') {
				pos++
			}
			if pos >= len(raw) || raw[pos] < '0' || raw[pos] > '9' {
				return 0, ErrMalformedJSON
			}
			for pos < len(raw) && raw[pos] >= '0' && raw[pos] <= '9' {
				pos++
			}
		}
		return pos, nil
	default:
		return 0, ErrMalformedJSON
	}
}
