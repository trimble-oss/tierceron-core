package memprotectopts

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"io"
	"unicode/utf8"
	"unsafe"

	"github.com/trimble-oss/tierceron-core/v2/internal/memtrace"
)

const lockedReadInitialSize = 4096

// LockedReadAll reads r to EOF directly into locked memory obtained up front,
// so the payload never lands in unprotected storage. Release the returned
// buffer with LockedFree once its sensitive content has been consumed.
func LockedReadAll(r io.Reader) ([]byte, error) {
	memtrace.Printf("LockedReadAll: allocate initial locked buffer")
	buf, err := LockedAlloc(lockedReadInitialSize)
	if err != nil {
		return nil, err
	}
	total := 0
	for {
		if total == len(buf) {
			memtrace.Printf("LockedReadAll: grow locked buffer, copy data, release old buffer")
			grown, err := LockedAlloc(len(buf) * 2)
			if err != nil {
				LockedFree(buf)
				return nil, err
			}
			copy(grown, buf[:total])
			if err := LockedFree(buf); err != nil {
				LockedFree(grown)
				return nil, err
			}
			buf = grown
		}
		memtrace.Printf("LockedReadAll: read directly into locked buffer")
		n, err := r.Read(buf[total:])
		total += n
		if err == io.EOF {
			memtrace.Printf("LockedReadAll: reached EOF")
			return buf[:total], nil
		}
		if err != nil {
			memtrace.Printf("LockedReadAll: reader failed; release locked buffer")
			LockedFree(buf)
			return nil, err
		}
	}
}

// ExtractLockedStrings decodes the named JSON string fields directly into
// locked memory and redacts their raw values in body. All occurrences are
// redacted; the first occurrence of each name is returned. The returned
// strings are views into locked memory and live until MemUnprotectAll.
func ExtractLockedStrings(body []byte, keys ...string) (map[string]string, error) {
	memtrace.Printf("ExtractLockedStrings: scan JSON for requested string fields")
	type fieldSpan struct {
		key        string
		start, end int
	}
	var spans []fieldSpan
	total := 0
	i := 0
	for i < len(body) {
		if body[i] != '"' {
			i++
			continue
		}
		keyStart := i + 1
		keyEnd, ok := scanJSONString(body, keyStart)
		if !ok {
			break
		}
		i = keyEnd + 1
		j := skipJSONSpace(body, i)
		if j >= len(body) || body[j] != ':' {
			continue
		}
		j = skipJSONSpace(body, j+1)
		if j >= len(body) || body[j] != '"' {
			continue
		}
		valStart := j + 1
		valEnd, ok := scanJSONString(body, valStart)
		if !ok {
			break
		}
		i = valEnd + 1
		key := body[keyStart:keyEnd]
		if bytes.IndexByte(key, '\\') >= 0 {
			decoded, err := jsontext.AppendUnquote(nil, body[keyStart-1:keyEnd+1])
			if err != nil {
				return nil, errors.New("invalid JSON field name")
			}
			key = decoded
		}
		for _, want := range keys {
			if string(key) == want {
				if !utf8.Valid(body[valStart:valEnd]) {
					return nil, errors.New("invalid UTF-8 in JSON string field")
				}
				spans = append(spans, fieldSpan{key: want, start: valStart, end: valEnd})
				// AppendUnquote reserves space for the entire quoted input.
				size := valEnd - valStart + 2
				if size > int(^uint(0)>>1)-total {
					return nil, errors.New("JSON string fields exceed allocation limit")
				}
				total += size
				break
			}
		}
	}
	extracted := make(map[string]string, len(spans))
	if len(spans) == 0 {
		memtrace.Printf("ExtractLockedStrings: no fields to extract")
		return extracted, nil
	}
	memtrace.Printf("ExtractLockedStrings: allocate locked storage for %d field(s)", len(spans))
	locked, err := LockedAlloc(total)
	if err != nil {
		return nil, err
	}
	offset := 0
	for _, span := range spans {
		memtrace.Printf("ExtractLockedStrings: decode field into locked storage")
		decoded, err := jsontext.AppendUnquote(locked[offset:offset], body[span.start-1:span.end+1])
		if unsafe.SliceData(decoded) != &locked[offset] {
			clear(decoded)
			return nil, errors.Join(errors.New("JSON string decoding escaped locked storage"), LockedFree(locked))
		}
		if err != nil {
			return nil, errors.Join(errors.New("invalid JSON string field"), LockedFree(locked))
		}
		if _, seen := extracted[span.key]; !seen {
			if len(decoded) == 0 {
				extracted[span.key] = ""
			} else {
				extracted[span.key] = unsafe.String(unsafe.SliceData(decoded), len(decoded))
			}
		}
		offset += len(decoded)
	}
	for _, span := range spans {
		memtrace.Printf("ExtractLockedStrings: redact source field")
		// Keep body valid JSON of identical shape while removing the secret.
		for p := span.start; p < span.end; p++ {
			body[p] = 'X'
		}
	}
	return extracted, nil
}

// scanJSONString returns the index of the closing quote of the JSON string
// whose content begins at i.
func scanJSONString(body []byte, i int) (int, bool) {
	for i < len(body) {
		switch body[i] {
		case '\\':
			i += 2
		case '"':
			return i, true
		default:
			i++
		}
	}
	return 0, false
}

func skipJSONSpace(body []byte, i int) int {
	for i < len(body) {
		switch body[i] {
		case ' ', '\t', '\n', '\r':
			i++
		default:
			return i
		}
	}
	return i
}

// ReleaseStringValues releases the protected string values of m and blanks
// them, so per-operation configuration does not accumulate locked memory.
// Values whose backing is shared with a map in shared are kept, as are
// pointer-typed entries, which share cached values by convention.
func ReleaseStringValues(m map[string]any, shared ...map[string]any) error {
	memtrace.Printf("ReleaseStringValues: identify shared backing to retain")
	retained := make(map[*byte]struct{})
	for _, sharedMap := range shared {
		for _, value := range sharedMap {
			switch v := value.(type) {
			case string:
				if len(v) > 0 {
					retained[unsafe.StringData(v)] = struct{}{}
				}
			case *string:
				if v != nil && len(*v) > 0 {
					retained[unsafe.StringData(*v)] = struct{}{}
				}
			}
		}
	}
	var result error
	for key, value := range m {
		text, isString := value.(string)
		if !isString || len(text) == 0 {
			continue
		}
		if _, keep := retained[unsafe.StringData(text)]; keep {
			memtrace.Printf("ReleaseStringValues: retain shared string")
			continue
		}
		memtrace.Printf("ReleaseStringValues: release unshared string owner")
		if err := MemRelease(nil, &text); err != nil {
			result = err
			continue
		}
		m[key] = text
	}
	return result
}
