package middleware_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/go-playground/validator/v10"
	"github.com/guttosm/go-observability/middleware"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The bodies of the validation tests. Every value a test sends holds marker, so that a value
// reaching a field name, a rule or a log line is found.
type (
	address struct {
		Zip string `json:"zip" binding:"required,len=8"`
	}

	item struct {
		SKU   string  `json:"sku" binding:"required"`
		Price float64 `json:"price" binding:"gt=0"`
	}

	signup struct {
		Email    string            `json:"email" binding:"required,email"`
		Password string            `json:"password" binding:"required,min=8,max=72"`
		Confirm  string            `json:"password_confirmation" binding:"omitempty,eqfield=Password"`
		Age      int               `json:"age" binding:"omitempty,gte=18"`
		Address  *address          `json:"address" binding:"omitempty"`
		Tags     []string          `json:"tags" binding:"omitempty,dive,max=5"`
		Items    []item            `json:"items" binding:"omitempty,dive"`
		Labels   map[string]string `json:"labels" binding:"omitempty,dive,keys,max=4,endkeys,max=3"`
		Owners   map[string]item   `json:"owners" binding:"omitempty,dive"`
		Channel  string            `binding:"omitempty,oneof=web app"`
		Ignored  string            `json:"-" binding:"omitempty,max=1"`
	}
)

// validSignup is a body that passes every rule, to which the tests add what must fail.
const validSignup = `"email":"someone@example.com","password":"long-enough-` + marker + `"`

// bind binds body, sent as JSON, to target, the way a handler does.
func bind(t *testing.T, body string, target any, limit int64) error {
	t.Helper()

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))

	if limit > 0 {
		c.Request.Body = http.MaxBytesReader(recorder, c.Request.Body, limit)
	}

	return c.ShouldBindJSON(target)
}

func TestValidationFields(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		body   string
		target func() any // what the body is bound to; a signup when nil
		limit  int64      // the limit of http.MaxBytesReader, when not zero
		wrap   func(err error) error
		want   []middleware.FieldError
	}{
		{
			name: "missing fields are named as the client sends them",
			body: `{}`,
			want: []middleware.FieldError{{Field: "email", Rule: "required"}, {Field: "password", Rule: "required"}},
		},
		{
			name: "the rule has its parameter, never the value",
			body: `{"email":"` + marker + `@","password":"` + marker + `"}`,
			want: []middleware.FieldError{{Field: "email", Rule: "email"}, {Field: "password", Rule: "min=8"}},
		},
		{
			name: "a parameter that names another field comes from the struct tag",
			body: `{` + validSignup + `,"password_confirmation":"S3cr3t-` + marker + `-9981"}`,
			want: []middleware.FieldError{{Field: "password_confirmation", Rule: "eqfield=Password"}},
		},
		{
			name: "a nested field has its path, without the root struct",
			body: `{` + validSignup + `,"address":{"zip":"` + marker + `-123"}}`,
			want: []middleware.FieldError{{Field: "address.zip", Rule: "len=8"}},
		},
		{
			name: "the items of a list are named without their index, once",
			body: `{` + validSignup + `,"items":[{"sku":"a","price":1},{"sku":"","price":-1},{"sku":"","price":-2}]}`,
			want: []middleware.FieldError{{Field: "items[].sku", Rule: "required"}, {Field: "items[].price", Rule: "gt=0"}},
		},
		{
			name: "the elements of a list of values are named without their index",
			body: `{` + validSignup + `,"tags":["ok","` + marker + `-too-long"]}`,
			want: []middleware.FieldError{{Field: "tags[]", Rule: "max=5"}},
		},
		{
			name: "the key of a map is a value of the request and is never written",
			body: `{` + validSignup + `,"labels":{"` + marker + `-key":"` + marker + `-value","k].x[":"ok"}}`,
			want: []middleware.FieldError{{Field: "labels[]", Rule: "max=4"}, {Field: "labels[]", Rule: "max=3"}},
		},
		{
			name: "a field under the key of a map keeps its own name only",
			body: `{` + validSignup + `,"owners":{"` + marker + `.key":{"sku":"","price":1}}}`,
			want: []middleware.FieldError{{Field: "owners[].sku", Rule: "required"}},
		},
		{
			name: "a field without a json name keeps the name of the struct field",
			body: `{` + validSignup + `,"Channel":"` + marker + `"}`,
			want: []middleware.FieldError{{Field: "Channel", Rule: "oneof=web app"}},
		},
		{
			name: "a value of the wrong type names its field",
			body: `{"age":"` + marker + `"}`,
			want: []middleware.FieldError{{Field: "age", Rule: "type"}},
		},
		{
			name: "a nested value of the wrong type names its top-level field",
			body: `{"address":{"zip":12345678}}`,
			want: []middleware.FieldError{{Field: "address", Rule: "type"}},
		},
		{
			name: "a value of the wrong type under the key of a map names no key",
			body: `{"owners":{"` + marker + `-key":{"price":"` + marker + `"}}}`,
			want: []middleware.FieldError{{Field: "owners", Rule: "type"}},
		},
		{
			name: "a value of the wrong type in a list names no index",
			body: `{"items":[{"sku":"a","price":1},{"sku":"b","price":"` + marker + `"}]}`,
			want: []middleware.FieldError{{Field: "items", Rule: "type"}},
		},
		{
			name:   "a value of the wrong type in a body bound to a map is the body",
			body:   `{"` + marker + `-key":"` + marker + `"}`,
			target: func() any { return &map[string]int{} },
			want:   []middleware.FieldError{{Field: "body", Rule: "type"}},
		},
		{
			name:   "a value of the wrong type in a body bound to a map of structs is the body",
			body:   `{"` + marker + `_key":{"price":"` + marker + `"}}`,
			target: func() any { return &map[string]struct{ Price float64 }{} },
			want:   []middleware.FieldError{{Field: "body", Rule: "type"}},
		},
		{
			name: "a body of the wrong type is the body",
			body: `["` + marker + `"]`,
			want: []middleware.FieldError{{Field: "body", Rule: "type"}},
		},
		{
			name: "invalid JSON is a malformed body",
			body: `{"email": ` + marker + `}`,
			want: []middleware.FieldError{{Field: "body", Rule: "malformed_json"}},
		},
		{
			name: "JSON cut short is a malformed body",
			body: `{"email":"` + marker,
			want: []middleware.FieldError{{Field: "body", Rule: "malformed_json"}},
		},
		{
			name: "no body at all is an empty body",
			body: ``,
			want: []middleware.FieldError{{Field: "body", Rule: "empty"}},
		},
		{
			name:  "a body over the limit is too large",
			body:  `{"email":"` + strings.Repeat(marker, 64) + `"}`,
			limit: 32,
			want:  []middleware.FieldError{{Field: "body", Rule: "too_large"}},
		},
		{
			name:   "a list of structs names the fields of its items",
			body:   `[{"sku":"a","price":1},{"sku":"` + marker + `","price":0}]`,
			target: func() any { return &[]item{} },
			want:   []middleware.FieldError{{Field: "[].price", Rule: "gt=0"}},
		},
		{
			name: "a wrapped error is still recognized",
			body: `{"email":"` + marker + `"}`,
			wrap: func(err error) error { return fmt.Errorf("bind signup: %w", err) },
			want: []middleware.FieldError{{Field: "email", Rule: "email"}, {Field: "password", Rule: "required"}},
		},
		{
			name: "joined errors are still recognized",
			body: ``,
			wrap: func(err error) error { return errors.Join(errors.New("first"), err) },
			want: []middleware.FieldError{{Field: "body", Rule: "empty"}},
		},
		{
			name: "any other error has no fields",
			body: `{` + validSignup + `}`,
			wrap: func(error) error { return errors.New(`strconv.Atoi: parsing "` + marker + `": invalid syntax`) },
		},
		{
			name: "no error has no fields",
			body: `{` + validSignup + `}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var target any = &signup{}
			if tt.target != nil {
				target = tt.target()
			}

			err := bind(t, tt.body, target, tt.limit)
			if tt.wrap != nil {
				err = tt.wrap(err)
			}

			got := middleware.ValidationFields(err)

			assert.Equal(t, tt.want, got)
			assert.NotContains(t, fmt.Sprint(got), marker)
		})
	}
}

func TestValidationFieldsAreBounded(t *testing.T) {
	t.Parallel()

	// wide has more invalid fields than a log line should list.
	type wide struct {
		Values [64]struct {
			A string `json:"a" binding:"required"`
		} `json:"values" binding:"dive"`
		F00, F01, F02, F03, F04, F05, F06, F07, F08, F09 string `binding:"required"`
		F10, F11, F12, F13, F14, F15, F16, F17, F18, F19 string `binding:"required"`
		F20, F21, F22, F23, F24, F25, F26, F27, F28, F29 string `binding:"required"`
		F30, F31, F32, F33, F34, F35, F36, F37, F38, F39 string `binding:"required"`
	}

	tests := []struct {
		name string
		body string
		want int
	}{
		{name: "the pairs stop at the maximum", body: `{}`, want: middleware.MaxValidationFields},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := middleware.ValidationFields(bind(t, tt.body, &wide{}, 0))

			require.Len(t, got, tt.want)
			assert.Equal(t, middleware.FieldError{Field: "values[].a", Rule: "required"}, got[0], "the 64 items are one pair")
		})
	}
}

// search is what a listing endpoint binds from its query or from a form: the names the client
// sends are in the form tags.
type search struct {
	Query    string `form:"q" binding:"required,max=5"`
	PageSize int    `form:"page_size" binding:"omitempty,lte=100"`
	Sort     string `form:"sort,default=name" binding:"oneof=name date"`
	Both     string `json:"both_json" form:"both_form" binding:"omitempty,max=2"`
	NoJSON   string `json:"-" form:"no_json" binding:"omitempty,max=2"`
	Unnamed  string `json:",omitempty" form:"unnamed" binding:"omitempty,max=2"`
	Neither  string `binding:"omitempty,max=2"`
	Unbound  string `form:"-" binding:"required"`
}

func TestValidationFieldsOfFormsAndQueries(t *testing.T) {
	t.Parallel()

	const valid = "q=ok&page_size=10&"

	unbound := middleware.FieldError{Field: "Unbound", Rule: "required"}

	tests := []struct {
		name   string
		values string // sent in the query, and in a form body
		want   []middleware.FieldError
	}{
		{
			name:   "fields are named by their form tag",
			values: "q=" + marker + "&page_size=500",
			want:   []middleware.FieldError{{Field: "q", Rule: "max=5"}, {Field: "page_size", Rule: "lte=100"}, unbound},
		},
		{
			name:   "a missing field is named by its form tag",
			values: "page_size=10",
			want:   []middleware.FieldError{{Field: "q", Rule: "required"}, unbound},
		},
		{
			name:   "the options of a form tag are not part of the name",
			values: valid + "sort=" + marker,
			want:   []middleware.FieldError{{Field: "sort", Rule: "oneof=name date"}, unbound},
		},
		{
			name:   "the json tag comes first when a field has both",
			values: valid + "both_form=" + marker,
			want:   []middleware.FieldError{{Field: "both_json", Rule: "max=2"}, unbound},
		},
		{
			name:   "a json tag of - or without a name falls back to the form tag",
			values: valid + "no_json=" + marker + "&unnamed=" + marker,
			want:   []middleware.FieldError{{Field: "no_json", Rule: "max=2"}, {Field: "unnamed", Rule: "max=2"}, unbound},
		},
		{
			name:   "a field with neither tag, or a form tag of -, keeps the name of the struct field",
			values: valid + "Neither=" + marker,
			want:   []middleware.FieldError{{Field: "Neither", Rule: "max=2"}, unbound},
		},
		{
			// gin answers a strconv error that names no field and quotes the value.
			name:   "a value of the wrong type has no fields",
			values: "q=ok&page_size=" + marker,
		},
	}

	sources := []struct {
		name string
		bind func(values string, target any) error
	}{
		{name: "query", bind: func(values string, target any) error {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodGet, "/?"+values, nil)

			return c.ShouldBindQuery(target)
		}},
		{name: "form", bind: func(values string, target any) error {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(values))
			c.Request.Header.Set("Content-Type", "application/x-www-form-urlencoded")

			return c.ShouldBind(target)
		}},
	}

	for _, tt := range tests {
		for _, source := range sources {
			t.Run(tt.name+"/"+source.name, func(t *testing.T) {
				t.Parallel()

				err := source.bind(tt.values, &search{})
				require.Error(t, err)

				got := middleware.ValidationFields(err)

				assert.Equal(t, tt.want, got)
				assert.NotContains(t, fmt.Sprint(got), marker)
			})
		}
	}
}

// TestValidationFieldsWithoutJSONNames covers a validator that reports the names of the Go
// fields: one that never had UseJSONFieldNames.
func TestValidationFieldsWithoutJSONNames(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		value any
		want  []middleware.FieldError
	}{
		{
			name:  "struct field names",
			value: signup{Email: marker, Password: "long-enough", Address: &address{}},
			want:  []middleware.FieldError{{Field: "Email", Rule: "email"}, {Field: "Address.Zip", Rule: "required"}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			validate := validator.New()
			validate.SetTagName("binding")

			got := middleware.ValidationFields(validate.Struct(tt.value))

			assert.Equal(t, tt.want, got)
			assert.NotContains(t, fmt.Sprint(got), marker)
		})
	}
}

// TestRequestLineNeverCarriesValues sends values through real gin binding, Fail and the request
// line with the shape on, and looks for them everywhere a value could leak to.
func TestRequestLineNeverCarriesValues(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		query      string
		body       string
		wantFields []any // error.fields of the line
	}{
		{
			name:       "rejected values",
			query:      "?token=" + marker + "-query&redirect=https%3A%2F%2F" + marker + ".example",
			body:       `{"email":"` + marker + `@x","password":"S3cr3t-` + marker + `-9981","password_confirmation":"S3cr3t-` + marker + `-0000","address":{"zip":"` + marker + `"}}`,
			wantFields: []any{"email:email", "password_confirmation:eqfield=Password", "address.zip:len=8"},
		},
		{
			name:       "a value of the wrong type",
			body:       `{"email":"` + marker + `@x.example","password":"S3cr3t-` + marker + `-9981","age":"` + marker + `"}`,
			wantFields: []any{"age:type"},
		},
		{
			name:       "a body that is not JSON",
			body:       `{"password":"S3cr3t-` + marker + `-9981", "email": ` + marker + `@x}`,
			wantFields: []any{"body:malformed_json"},
		},
		{
			name:       "values as the keys of a map",
			body:       `{"email":"a@b.example","password":"S3cr3t-` + marker + `-9981","labels":{"` + marker + `-cpf-52998224725":"` + marker + `"}}`,
			wantFields: []any{"labels[]:max=4", "labels[]:max=3"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var fields []middleware.FieldError

			request := httptest.NewRequest(http.MethodPost, "/signup"+tt.query, strings.NewReader(tt.body))
			request.Header.Set("Content-Type", "application/json; charset=utf-8")

			got := serve(t, request, func(router *gin.Engine) {
				router.POST("/signup", func(c *gin.Context) {
					var body signup
					if err := c.ShouldBindJSON(&body); err != nil {
						fields = middleware.ValidationFields(err)
						middleware.Fail(c, http.StatusBadRequest, middleware.Outcome{Code: "invalid_request"}, err)
						c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})

						return
					}

					c.Status(http.StatusCreated)
				})
			}, middleware.WithRequestShape())

			require.Equal(t, http.StatusBadRequest, got.response.Code)
			assert.NotContains(t, fmt.Sprint(fields), marker)
			assert.NotContains(t, got.line, marker)

			assert.Equal(t, tt.wantFields, got.group("error")["fields"])
			assert.Equal(t, "invalid_request", got.group("error")["code"])
			assert.Equal(t, "validation", got.group("error")["kind"])
			assert.NotEmpty(t, got.group("http", "request")["fields"], "the names of what was sent are there")
		})
	}
}
