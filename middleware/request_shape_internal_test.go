package middleware

import (
	"bytes"
	"cmp"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// countingPool counts the buffers taken and given back, which a sync.Pool cannot tell.
type countingPool struct {
	mu       sync.Mutex
	taken    int
	returned int
	dirty    int // buffers given back without being emptied
}

func (p *countingPool) Get() any {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.taken++
	buffer := make([]byte, 0, 8)

	return &buffer
}

func (p *countingPool) Put(buffer any) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.returned++

	if held, ok := buffer.(*[]byte); !ok || len(*held) != 0 {
		p.dirty++
	}
}

func TestShapeBuffersGoBackToThePool(t *testing.T) {
	t.Parallel()

	const body = `{"email":"x","password":"y","more":"zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz"}`

	tests := []struct {
		name         string
		contentType  string // application/json when empty
		handler      func(c *gin.Context)
		wantBuffers  int  // buffers taken, and given back
		wantReplaced bool // the handler left its own body in the request
	}{
		{name: "a body read to its end", handler: func(c *gin.Context) { _, _ = io.Copy(io.Discard, c.Request.Body) }, wantBuffers: 1},
		{name: "a body read in part", handler: func(c *gin.Context) { _, _ = c.Request.Body.Read(make([]byte, 4)) }, wantBuffers: 1},
		{name: "a body nobody read takes no buffer", handler: func(*gin.Context) {}},
		{
			name: "a body whose fields are not read takes no buffer", contentType: "application/octet-stream",
			handler: func(c *gin.Context) { _, _ = io.Copy(io.Discard, c.Request.Body) },
		},
		{
			name: "a body read through the handler's own limit",
			handler: func(c *gin.Context) {
				c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<10)
				_, _ = io.Copy(io.Discard, c.Request.Body)
			},
			wantBuffers: 1, wantReplaced: true,
		},
		{
			name: "a body replaced before any read",
			handler: func(c *gin.Context) {
				c.Request.Body = io.NopCloser(strings.NewReader("other"))
				_, _ = io.Copy(io.Discard, c.Request.Body)
			},
			wantReplaced: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			pool := &countingPool{}
			inspector := newShapeInspector(RequestShapeLimits{MaxBytes: 16})
			inspector.buffers = pool

			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
			c.Request.Header.Set("Content-Type", cmp.Or(tt.contentType, "application/json"))
			original := c.Request.Body

			watch := inspector.watch(c.Request)
			recorder := watch.recorder
			require.NotNil(t, recorder)

			tt.handler(c)

			attrs := inspector.appendShape(nil, c, watch)

			assert.Equal(t, tt.wantBuffers, pool.taken)
			assert.Equal(t, pool.taken, pool.returned, "every buffer taken is given back")
			assert.Zero(t, pool.dirty, "buffers are given back empty")
			assert.NotEmpty(t, attrs)

			if tt.wantReplaced {
				assert.NotEqual(t, original, c.Request.Body)
			} else {
				assert.Equal(t, original, c.Request.Body, "the request has its own body again")
			}

			// A handler may have kept the recorder: it still reads its body, and records nothing.
			rest, err := io.ReadAll(recorder)
			require.NoError(t, err)
			assert.Equal(t, pool.taken, pool.returned, "a read after the request takes no buffer")
			assert.LessOrEqual(t, len(rest), len(body))
		})
	}
}

// TestBodyRecorderReadWhileFinishing covers a handler that left a goroutine reading the body:
// finishing the recording while it reads must be safe (the test runs with -race), and what it
// reads afterwards must not reach a buffer that went back to the pool.
func TestBodyRecorderReadWhileFinishing(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		limit int
	}{
		{name: "limit below the body", limit: 1 << 10},
		{name: "limit above the body", limit: 1 << 20},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			pool := &countingPool{}
			source := bytes.NewReader(bytes.Repeat([]byte("x"), 64<<10))
			recorder := &bodyRecorder{source: io.NopCloser(source), buffers: pool, limit: tt.limit}

			// The reader is the goroutine a handler left behind; it is awaited below.
			var reader sync.WaitGroup

			started := make(chan struct{})

			reader.Go(func() {
				chunk := make([]byte, 64)

				_, _ = recorder.Read(chunk)
				close(started)

				for {
					if _, err := recorder.Read(chunk); err != nil {
						return
					}
				}
			})

			<-started

			read, buffer, _ := recorder.finish()
			require.NotNil(t, buffer)

			captured := len(*buffer)

			reader.Wait()

			assert.Positive(t, read)
			assert.LessOrEqual(t, captured, tt.limit)
			assert.Len(t, *buffer, captured, "nothing is recorded after finish")
			assert.Zero(t, source.Len(), "the reader still reached the end of the body")
			assert.Equal(t, 1, pool.taken)
		})
	}
}

func TestJSONKeys(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		data string
		want []string
	}{
		{name: "empty", data: ``},
		{name: "only spaces", data: " \n\t\r"},
		{name: "an object just opened", data: `{`},
		{name: "a key just opened", data: `{"`},
		{name: "a key ending in an escape", data: `{"a\`},
		{name: "a value ending in an escape", data: `{"a":"\`, want: []string{"a"}},
		{name: "closers without openers", data: `}]}]`},
		{name: "an object closed twice", data: `{"a":1}}"b":2`, want: []string{"a"}},
		{name: "what follows the object is ignored", data: `{"a":1} {"b":2}`, want: []string{"a"}},
		{name: "deep nesting keeps the top level only", data: `{"a":` + strings.Repeat(`{"x":[`, 5000) + `"deep"` + strings.Repeat(`]}`, 5000) + `,"b":1}`, want: []string{"a", "b"}},
		{name: "a number at the top level", data: `42`},
		{name: "an empty object", data: `{}`},
		{name: "a byte order mark is not JSON", data: "\xef\xbb\xbf{\"a\":1}"},
		{name: "invalid UTF-8 in a key", data: "{\"a\xff\xfeb\":1}", want: []string{"a??b"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			set := nameSet{maxNames: DefaultShapeMaxNames, maxLength: DefaultShapeMaxNameLength}

			assert.NotPanics(t, func() { jsonKeys([]byte(tt.data), &set) })
			assert.Equal(t, tt.want, set.sorted())
		})
	}
}

// FuzzJSONKeys checks, on any input, that the walk does not panic and only returns sanitized
// names, and, on a valid JSON object, that it returns exactly the keys encoding/json finds.
func FuzzJSONKeys(f *testing.F) {
	for _, seed := range []string{
		`{"email":"a@b","password":"x","nested":{"k":[1,{"z":null}]},"n":1.5e3,"t":true}`,
		`{"a":"}","b":"{\"","c":[["]"]],"a":2}`,
		`[{"a":1}]`, `{"a":`, `{"a" "b" : , }`, `"{"`, `{"ключ":1,"k y":2}`, ``,
	} {
		f.Add([]byte(seed))
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		set := nameSet{maxNames: 1 << 20, maxLength: 1 << 20}
		jsonKeys(data, &set)

		got := set.sorted()

		for _, name := range got {
			for i := range len(name) {
				if !isNameByte(name[i]) && name[i] != '?' {
					t.Fatalf("name %q of %q is not sanitized", name, data)
				}
			}
		}

		// Escapes are written as they are sent, so only bodies without them compare to the
		// decoded keys.
		var object map[string]json.RawMessage
		if !utf8.Valid(data) || bytes.ContainsRune(data, '\\') || json.Unmarshal(data, &object) != nil || object == nil {
			return
		}

		var want []string

		for key := range object {
			name := string(appendSanitized(nil, key, 1<<20, false))
			if name != "" && !slices.Contains(want, name) {
				want = append(want, name)
			}
		}

		slices.Sort(want)

		if !slices.Equal(want, got) {
			t.Fatalf("keys of %q: got %q, want %q", data, got, want)
		}
	})
}
