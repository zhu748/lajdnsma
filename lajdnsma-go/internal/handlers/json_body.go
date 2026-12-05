package handlers

import (
	"bytes"
	"encoding/binary"
	"mime"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"lajdnsma-go/internal/core"
)

func isJSONMediaType(contentType string) bool {
	if contentType == "" {
		return true
	}
	mediaType, _, _ := mime.ParseMediaType(contentType)
	main, subtype, _ := strings.Cut(mediaType, "/")
	return main == "application" && (subtype == "json" || strings.HasSuffix(subtype, "+json"))
}

// normalizeJSONEncoding follows the UTF detection used by json.loads on bytes.
func normalizeJSONEncoding(body []byte) ([]byte, bool) {
	const (
		utf8BOM    = "\xef\xbb\xbf"
		utf16BEBOM = "\xfe\xff"
		utf16LEBOM = "\xff\xfe"
		utf32BEBOM = "\x00\x00\xfe\xff"
		utf32LEBOM = "\xff\xfe\x00\x00"
	)
	switch {
	case bytes.HasPrefix(body, []byte(utf8BOM)):
		body = body[len(utf8BOM):]
	case bytes.HasPrefix(body, []byte(utf32BEBOM)):
		return decodeWideJSON(body[len(utf32BEBOM):], binary.BigEndian, 4)
	case bytes.HasPrefix(body, []byte(utf32LEBOM)):
		return decodeWideJSON(body[len(utf32LEBOM):], binary.LittleEndian, 4)
	case bytes.HasPrefix(body, []byte(utf16BEBOM)):
		return decodeWideJSON(body[len(utf16BEBOM):], binary.BigEndian, 2)
	case bytes.HasPrefix(body, []byte(utf16LEBOM)):
		return decodeWideJSON(body[len(utf16LEBOM):], binary.LittleEndian, 2)
	case len(body) >= 4 && body[0] == 0 && body[1] == 0:
		return decodeWideJSON(body, binary.BigEndian, 4)
	case len(body) >= 4 && body[1] == 0 && body[2] == 0 && body[3] == 0:
		return decodeWideJSON(body, binary.LittleEndian, 4)
	case (len(body) >= 4 || len(body) == 2) && body[0] == 0:
		return decodeWideJSON(body, binary.BigEndian, 2)
	case (len(body) >= 4 || len(body) == 2) && body[1] == 0:
		return decodeWideJSON(body, binary.LittleEndian, 2)
	}
	return body, utf8.Valid(body)
}

func decodeWideJSON(body []byte, order binary.ByteOrder, width int) ([]byte, bool) {
	if len(body)%width != 0 {
		return nil, false
	}
	out := make([]byte, 0, len(body)/width)
	for len(body) > 0 {
		var r rune
		if width == 4 {
			value := order.Uint32(body)
			if value > utf8.MaxRune {
				return nil, false
			}
			r = rune(value)
		} else {
			r = rune(order.Uint16(body))
			if r >= 0xD800 && r <= 0xDBFF && len(body) >= 4 {
				if low := rune(order.Uint16(body[2:])); low >= 0xDC00 && low <= 0xDFFF {
					r = utf16.DecodeRune(r, low)
					body = body[2:]
				}
			}
		}
		if r >= 0xD800 && r <= 0xDFFF {
			out = append(out, '\\', 'u', 'd', hexDigit(r>>8), hexDigit(r>>4), hexDigit(r))
		} else {
			out = utf8.AppendRune(out, r)
		}
		body = body[width:]
	}
	return out, true
}

func hexDigit(r rune) byte {
	return "0123456789abcdef"[r&15]
}

func parseWireJSON(body []byte) (any, *pyJSONErr) {
	// Go normally normalizes isolated UTF-16 escapes to U+FFFD. In the
	// fallback parser we preserve them until FastAPI-style error serialization.
	if !bytes.Contains(body, []byte(`\ud`)) && !bytes.Contains(body, []byte(`\uD`)) {
		if value, err := core.Unmarshal(body); err == nil {
			return value, nil
		}
	}
	if err, ok := pyJSONScan(body); !ok {
		return nil, err
	}
	return pyParseJSON(body), nil
}

func invalidValidationString(value any) bool {
	switch value := value.(type) {
	case string:
		return !utf8.ValidString(value)
	case []any:
		for _, item := range value {
			if invalidValidationString(item) {
				return true
			}
		}
	case map[string]any:
		for key, item := range value {
			if !utf8.ValidString(key) || invalidValidationString(item) {
				return true
			}
		}
	}
	return false
}
