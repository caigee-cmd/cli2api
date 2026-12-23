package providers

import (
	"bytes"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
)

// NormalizeJSONBody converts the common non-UTF-8 encoding used by some
// Chinese relay error pages (GB18030/GBK) into UTF-8 before JSON decoding.
// Valid UTF-8 is returned unchanged. If a body is neither valid UTF-8 nor
// decodable GB18030, the original bytes are returned so the caller still
// surfaces the real parse error instead of losing the response.
func NormalizeJSONBody(raw []byte) []byte {
	raw = bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf})
	if utf8.Valid(raw) {
		return raw
	}
	decoded, err := simplifiedchinese.GB18030.NewDecoder().Bytes(raw)
	if err == nil && utf8.Valid(decoded) && !bytes.ContainsRune(decoded, utf8.RuneError) {
		return decoded
	}
	// The decoder replaces malformed sequences with U+FFFD instead of
	// returning an error. A replacement character here means the body was
	// not a clean GB18030 document; keep the original bytes so the caller
	// reports the real decode failure rather than a sanitized guess.
	return raw
}
