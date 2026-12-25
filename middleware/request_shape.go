package middleware

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
)

// The default caps of WithRequestShape.
const (
	// DefaultShapeMaxBytes is how much of the body is looked at for field names.
	DefaultShapeMaxBytes = 64 << 10
	// DefaultShapeMaxNames is the most names of http.request.fields, and of
	// http.request.query_keys.
	DefaultShapeMaxNames = 32
	// DefaultShapeMaxNameLength is the longest name written; longer ones are cut.
	DefaultShapeMaxNameLength = 64
)

// maxContentTypeLength is the longest http.request.content_type written.
const maxContentTypeLength = 128

// The media types whose field names are read.
const (
	mediaTypeJSON   = "application/json"
	mediaSuffixJSON = "+json"
	mediaTypeForm   = "application/x-www-form-urlencoded"
)

// RequestShapeLimits are the caps of WithRequestShapeLimits. A field that is zero or negative
// keeps its default.
type RequestShapeLimits struct {
	// MaxBytes is how much of the body is looked at for field names. Default
	// DefaultShapeMaxBytes.
	MaxBytes int
	// MaxNames is the most names of http.request.fields, and of http.request.query_keys.
	// Default DefaultShapeMaxNames.
	MaxNames int
	// MaxNameLength is the longest name written; longer ones are cut. Default
	// DefaultShapeMaxNameLength.
	MaxNameLength int
}

// withDefaults returns the limits with every unset field at its default.
func (l RequestShapeLimits) withDefaults() RequestShapeLimits {
	if l.MaxBytes <= 0 {
		l.MaxBytes = DefaultShapeMaxBytes
	}

	if l.MaxNames <= 0 {
		l.MaxNames = DefaultShapeMaxNames
	}

	if l.MaxNameLength <= 0 {
		l.MaxNameLength = DefaultShapeMaxNameLength
	}

	return l
}

// shapeInspector describes the shape of requests: the names of what was sent, never a value.
// One inspector serves every request of a RequestLogger; its pool holds the buffers the bodies
// are copied to.
type shapeInspector struct {
	limits  RequestShapeLimits
	buffers bufferPool
}

// bufferPool is what the inspector needs of a sync.Pool of *[]byte, so a test can count what is
// taken and given back.
type bufferPool interface {
	Get() any
	Put(buffer any)
}

// newShapeInspector returns an inspector with the given caps.
func newShapeInspector(limits RequestShapeLimits) *shapeInspector {
	return &shapeInspector{
		limits: limits.withDefaults(),
		buffers: &sync.Pool{New: func() any {
			buffer := make([]byte, 0, 1024)
			return &buffer
		}},
	}
}

// bodyKind is how the field names of a body are read.
type bodyKind int

const (
	// bodyOpaque is a body whose fields are not read: only its size is.
	bodyOpaque bodyKind = iota
	bodyJSON
	bodyForm
)

// requestWatch is what the inspector keeps of one request while its handlers run.
type requestWatch struct {
	contentType string
	kind        bodyKind
	query       string
	// recorder is the body now in the request; nil when the request has no body.
	recorder *bodyRecorder
}

// watch notes the media type and the query of the request and wraps its body, so that what the
// handlers read of it is counted and, for JSON and forms, also copied, up to MaxBytes. Nothing
// is read here: a body the handlers never read is never looked at.
func (s *shapeInspector) watch(request *http.Request) requestWatch {
	watch := requestWatch{contentType: mediaType(request.Header.Get("Content-Type")), query: request.URL.RawQuery}

	switch {
	case watch.contentType == mediaTypeJSON || strings.HasSuffix(watch.contentType, mediaSuffixJSON):
		watch.kind = bodyJSON
	case watch.contentType == mediaTypeForm:
		watch.kind = bodyForm
	}

	if request.Body == nil || request.Body == http.NoBody {
		return watch
	}

	watch.recorder = &bodyRecorder{source: request.Body, buffers: s.buffers}
	if watch.kind != bodyOpaque {
		watch.recorder.limit = s.limits.MaxBytes
	}

	request.Body = watch.recorder

	return watch
}

// appendShape appends the http.request and http.response groups of the request to attrs, the
// members of the http group. It gives the buffer of the recorder back to the pool and puts the
// original body back in the request.
//
// Parameters:
//   - attrs: the members of the http group so far.
//   - c: the context of the request, after the handlers ran.
//   - watch: what watch returned for the request.
func (s *shapeInspector) appendShape(attrs []slog.Attr, c *gin.Context, watch requestWatch) []slog.Attr {
	request := make([]slog.Attr, 0, 6)

	if watch.contentType != "" {
		request = append(request, slog.String("content_type", watch.contentType))
	}

	var (
		read     int64
		captured *[]byte
		cut      bool
	)

	if watch.recorder != nil {
		read, captured, cut = watch.recorder.finish()

		// A handler that replaced the body keeps its own; otherwise the original is put back,
		// so nothing outside this middleware holds the recorder.
		if c.Request.Body == watch.recorder {
			c.Request.Body = watch.recorder.source
		}
	}

	if read == 0 && c.Request.ContentLength > 0 {
		read = c.Request.ContentLength
	}

	if read > 0 {
		request = append(request, slog.Int64("body_bytes", read))
	}

	if captured != nil {
		fields := nameSet{maxNames: s.limits.MaxNames, maxLength: s.limits.MaxNameLength}

		if watch.kind == bodyJSON {
			jsonKeys(*captured, &fields)
		} else {
			formKeys(*captured, cut, &fields)
		}

		*captured = (*captured)[:0]
		s.buffers.Put(captured)

		if names := fields.sorted(); len(names) > 0 {
			request = append(request, slog.Any("fields", names))
		}

		if cut || fields.truncated {
			request = append(request, slog.Bool("fields_truncated", true))
		}
	}

	if watch.query != "" {
		keys := nameSet{maxNames: s.limits.MaxNames, maxLength: s.limits.MaxNameLength}
		formKeys(watch.query, false, &keys)

		if names := keys.sorted(); len(names) > 0 {
			request = append(request, slog.Any("query_keys", names))
		}

		if keys.truncated {
			request = append(request, slog.Bool("query_keys_truncated", true))
		}
	}

	if len(request) > 0 {
		attrs = append(attrs, slog.Attr{Key: "request", Value: slog.GroupValue(request...)})
	}

	if size := c.Writer.Size(); size >= 0 {
		attrs = append(attrs, slog.Group("response", slog.Int("body_bytes", size)))
	}

	return attrs
}

// bodyRecorder is a request body that counts what is read through it and copies it, up to limit
// bytes, into a pooled buffer. It never reads by itself, so the handlers read exactly what they
// would without it. With a limit of zero it only counts.
//
// The recorder itself is not pooled: a handler may keep it past the request (inside an
// http.MaxBytesReader, for example), and it must then go on reading its own body. After finish
// it only passes reads through.
type bodyRecorder struct {
	source  io.ReadCloser
	buffers bufferPool
	limit   int

	// mu guards the fields below: finish may run while a goroutine the handler left behind is
	// still reading.
	mu       sync.Mutex
	buffer   *[]byte // from buffers at the first read; nil before it and after finish
	read     int64   // bytes read through the recorder
	cut      bool    // more was read than the buffer holds
	finished bool
}

// Read reads from the body and records what was read.
func (r *bodyRecorder) Read(p []byte) (int, error) {
	n, err := r.source.Read(p)
	if n > 0 {
		r.record(p[:n])
	}

	return n, err
}

// Close closes the body.
func (r *bodyRecorder) Close() error { return r.source.Close() }

// record counts chunk and copies it to the buffer, up to the limit.
func (r *bodyRecorder) record(chunk []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.finished {
		return
	}

	r.read += int64(len(chunk))

	if r.limit == 0 {
		return
	}

	if r.buffer == nil {
		r.buffer, _ = r.buffers.Get().(*[]byte)
		if r.buffer == nil {
			return
		}
	}

	if room := r.limit - len(*r.buffer); len(chunk) > room {
		chunk = chunk[:room]
		r.cut = true
	}

	*r.buffer = append(*r.buffer, chunk...)
}

// finish stops the recording and hands over what was recorded.
//
// Returns:
//   - int64: the bytes the handlers read.
//   - *[]byte: the buffer holding the first bytes read, for the caller to give back to the
//     pool; nil when nothing was copied.
//   - bool: whether more was read than the buffer holds.
func (r *bodyRecorder) finish() (int64, *[]byte, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	buffer := r.buffer
	r.buffer = nil
	r.finished = true

	return r.read, buffer, r.cut
}

// nameSet collects distinct, sanitized names, up to maxNames.
//
// The names are written one after another into one buffer, each ended by a zero byte, which no
// sanitized name holds: a request with twelve fields costs one string, not twelve.
type nameSet struct {
	names     []byte
	count     int
	maxNames  int
	maxLength int
	// truncated is set when a name was left out because the set was full.
	truncated bool
}

// sorted returns the names in order, or nil when there are none.
func (s *nameSet) sorted() []string {
	if s.count == 0 {
		return nil
	}

	all := string(s.names)
	list := make([]string, 0, s.count)

	for len(all) > 0 {
		end := strings.IndexByte(all, 0)
		list = append(list, all[:end])
		all = all[end+1:]
	}

	slices.Sort(list)

	return list
}

// holds reports whether name is in the set.
func (s *nameSet) holds(name []byte) bool {
	for rest := s.names; len(rest) > 0; {
		end := bytes.IndexByte(rest, 0)
		if bytes.Equal(rest[:end], name) {
			return true
		}

		rest = rest[end+1:]
	}

	return false
}

// addName adds the sanitized form of raw to the set, unless it is empty or already there.
//
// Parameters:
//   - set: the set.
//   - raw: the name as it was sent.
//   - percentEncoded: whether raw is percent-encoded, as the keys of a form or a query are.
//
// Returns:
//   - bool: false when the set is full and raw was left out, so the caller can stop.
func addName[S ~string | ~[]byte](set *nameSet, raw S, percentEncoded bool) bool {
	if set.names == nil {
		set.names = make([]byte, 0, 128)
	}

	// The name is written after the ones of the set, and kept only when it is a new one.
	start := len(set.names)
	set.names = appendSanitized(set.names, raw, start+set.maxLength, percentEncoded)
	name := set.names[start:]
	set.names = set.names[:start]

	if len(name) == 0 || set.holds(name) {
		return true
	}

	if set.count >= set.maxNames {
		set.truncated = true
		return false
	}

	set.names = append(set.names[:start+len(name)], 0)
	set.count++

	return true
}

// appendSanitized appends raw to dst with every character outside [A-Za-z0-9_.-] replaced by
// "?", until dst holds limit bytes. A character of several bytes becomes one "?".
func appendSanitized[S ~string | ~[]byte](dst []byte, raw S, limit int, percentEncoded bool) []byte {
	for i := 0; i < len(raw) && len(dst) < limit; i++ {
		b := raw[i]

		if percentEncoded && b == '%' && i+2 < len(raw) {
			high, highOK := unhex(raw[i+1])
			low, lowOK := unhex(raw[i+2])

			if highOK && lowOK {
				b = high<<4 | low
				i += 2
			}
		}

		switch {
		case isNameByte(b):
			dst = append(dst, b)
		case b >= 0x80 && b < 0xC0:
			// A continuation byte of UTF-8: its character already became one "?".
		default:
			dst = append(dst, '?')
		}
	}

	return dst
}

// isNameByte reports whether b may appear in a logged name.
func isNameByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' || b == '.' || b == '-'
}

// unhex returns the value of a hexadecimal digit, and whether b is one.
func unhex(b byte) (byte, bool) {
	switch {
	case b >= '0' && b <= '9':
		return b - '0', true
	case b >= 'a' && b <= 'f':
		return b - 'a' + 10, true
	case b >= 'A' && b <= 'F':
		return b - 'A' + 10, true
	default:
		return 0, false
	}
}

// jsonKeys adds the keys of the top-level object of data to set. It walks the tokens of data,
// tracks the depth and looks only at the strings in key position at depth one: no value is
// decoded, copied or kept. Data that is not an object has no keys; data that is cut short or is
// not valid JSON gives the keys seen up to that point.
func jsonKeys(data []byte, set *nameSet) {
	start := 0
	for start < len(data) && isJSONSpace(data[start]) {
		start++
	}

	if start >= len(data) || data[start] != '{' {
		return
	}

	depth, expectKey := 1, true

	for i := start + 1; i < len(data) && depth > 0; i++ {
		switch data[i] {
		case '"':
			end := jsonStringEnd(data, i+1)
			if end < 0 {
				return
			}

			if depth == 1 && expectKey {
				if !addName(set, data[i+1:end], false) {
					return
				}

				expectKey = false
			}

			i = end
		case '{', '[':
			depth++
		case '}', ']':
			depth--
		case ',':
			if depth == 1 {
				expectKey = true
			}
		}
	}
}

// jsonStringEnd returns the index of the quote closing the JSON string whose content starts at
// from, or -1 when data ends first. A quote closes the string unless an odd number of
// backslashes precedes it.
func jsonStringEnd(data []byte, from int) int {
	for search := from; ; {
		offset := bytes.IndexByte(data[search:], '"')
		if offset < 0 {
			return -1
		}

		quote := search + offset

		backslashes := 0
		for i := quote - 1; i >= from && data[i] == '\\'; i-- {
			backslashes++
		}

		if backslashes%2 == 0 {
			return quote
		}

		search = quote + 1
	}
}

// isJSONSpace reports whether b is JSON whitespace.
func isJSONSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

// formKeys adds the keys of a form body or of a query string ("a=1&b=2") to set. No value is
// decoded, copied or kept.
//
// Parameters:
//   - data: the encoded pairs.
//   - cut: whether data stops before its end, so that its last key may be incomplete.
//   - set: where the keys go.
func formKeys[S ~string | ~[]byte](data S, cut bool, set *nameSet) {
	for start := 0; start < len(data); {
		end, keyEnd := start, -1

		for ; end < len(data) && data[end] != '&'; end++ {
			if keyEnd < 0 && data[end] == '=' {
				keyEnd = end
			}
		}

		last := end == len(data)
		if keyEnd < 0 {
			if last && cut {
				return
			}

			keyEnd = end
		}

		if !addName(set, data[start:keyEnd], true) {
			return
		}

		start = end + 1
	}
}

// mediaType returns the media type of a Content-Type header, in lower case and without its
// parameters, with every unexpected character replaced by "?".
func mediaType(header string) string {
	value, _, _ := strings.Cut(header, ";")
	value = strings.TrimSpace(value)

	clean := len(value) <= maxContentTypeLength

	for i := 0; clean && i < len(value); i++ {
		clean = isMediaTypeByte(value[i])
	}

	if clean {
		return value
	}

	var b strings.Builder

	for i := 0; i < len(value) && i < maxContentTypeLength; i++ {
		c := value[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}

		if !isMediaTypeByte(c) {
			c = '?'
		}

		b.WriteByte(c)
	}

	return b.String()
}

// isMediaTypeByte reports whether b may appear in a logged media type.
func isMediaTypeByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '/' || b == '+' || b == '.' || b == '-' || b == '_'
}
