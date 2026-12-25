package middleware

import (
	"log/slog"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// Kind classifies why a request did not succeed.
type Kind string

// The kinds of a failed request, written under error.kind on the request line.
const (
	KindValidation     Kind = "validation"
	KindAuthentication Kind = "authentication"
	KindAuthorization  Kind = "authorization"
	KindNotFound       Kind = "not_found"
	KindConflict       Kind = "conflict"
	KindRateLimited    Kind = "rate_limited"
	KindDependency     Kind = "dependency"
	KindInternal       Kind = "internal"
)

// KindFromStatus maps an HTTP status to a Kind.
//
// Parameters:
//   - status: the status of the response.
//
// Returns:
//   - Kind: "" below 400; validation for 400 and 422; authentication for 401; authorization
//     for 403; not_found for 404; conflict for 409; rate_limited for 429; dependency for 502,
//     503 and 504; internal for every other 5xx; validation for every other 4xx.
func KindFromStatus(status int) Kind {
	switch {
	case status < http.StatusBadRequest:
		return ""
	case status == http.StatusUnauthorized:
		return KindAuthentication
	case status == http.StatusForbidden:
		return KindAuthorization
	case status == http.StatusNotFound:
		return KindNotFound
	case status == http.StatusConflict:
		return KindConflict
	case status == http.StatusTooManyRequests:
		return KindRateLimited
	case status == http.StatusBadGateway, status == http.StatusServiceUnavailable, status == http.StatusGatewayTimeout:
		return KindDependency
	case status >= http.StatusInternalServerError:
		return KindInternal
	default:
		return KindValidation
	}
}

// FieldError is one rejected field: its name and the rule it broke. It never holds the
// rejected value.
type FieldError struct {
	// Field is the name of the field, as the client sent it: "email", "address.zip".
	Field string
	// Rule is the rule the field broke: "required", "min=8", "type".
	Rule string
}

// String returns "field:rule", the form of error.fields.
func (f FieldError) String() string { return f.Field + ":" + f.Rule }

// Outcome is why the service answered as it did. RequestLogger writes it on the request line.
//
// Every field is written to the log as it is, so none may hold a value taken from the request
// or the response: codes, reasons and field names are names the service defines.
type Outcome struct {
	// Code is the stable code the client received, such as "invalid_credentials".
	Code string
	// Kind classifies the failure. Empty means KindFromStatus of the response status.
	Kind Kind
	// Reason is an optional short machine-readable reason, such as "account_locked". It is
	// never free text from the request.
	Reason string
	// Fields are the rejected fields of a validation failure. Optional.
	Fields []FieldError
}

// summary is the error.message of the outcome: the fields when there are any ("email: required;
// password: min=8"), else the reason, else the code.
func (o Outcome) summary() string {
	if len(o.Fields) == 0 {
		if o.Reason != "" {
			return o.Reason
		}

		return o.Code
	}

	var b strings.Builder

	for i, field := range o.Fields {
		if i > 0 {
			b.WriteString("; ")
		}

		b.WriteString(field.Field)
		b.WriteString(": ")
		b.WriteString(field.Rule)
	}

	return b.String()
}

// outcomeKey and logAttrsKey are the keys of the outcome and of the extra attributes in the gin
// context. Their types are private, so no other package can collide with them.
type (
	outcomeKey  struct{}
	logAttrsKey struct{}
)

// SetOutcome records why the request is answered as it is. RequestLogger writes it as
// error.code, error.kind, error.message and error.fields. A later call replaces the outcome.
//
// It does not touch the span: a client error (4xx) must not mark the server span as failed. For
// a 5xx also call c.Error, or use Fail, which does both.
//
// Parameters:
//   - c: the context of the request.
//   - o: the outcome. It must not hold values taken from the request or the response.
func SetOutcome(c *gin.Context, o Outcome) {
	c.Set(outcomeKey{}, o)
}

// OutcomeOf returns the outcome recorded with SetOutcome or Fail.
//
// Parameters:
//   - c: the context of the request.
//
// Returns:
//   - Outcome: the recorded outcome, or the zero Outcome.
//   - bool: whether an outcome was recorded.
func OutcomeOf(c *gin.Context) (Outcome, bool) {
	value, found := c.Get(outcomeKey{})
	if !found {
		return Outcome{}, false
	}

	outcome, ok := value.(Outcome)

	return outcome, ok
}

// Fail records why the request failed and aborts it. It is the one call of a handler or a
// middleware that answers an error: the application then writes its own status and body.
//
// Parameters:
//   - c: the context of the request.
//   - status: the status the application answers.
//   - o: the outcome. An empty Kind becomes KindFromStatus(status). Empty Fields are filled
//     from ValidationFields(err) when the kind is validation.
//   - err: the error behind the failure, or nil.
//
// Behavior:
//   - SetOutcome is always called.
//   - c.Error(err) is called only when status >= 500 and err is not nil: otelgin marks the
//     server span as failed whenever c.Errors is not empty, whatever the status, and a client
//     error is not a failure of the service.
//   - The remaining handlers are aborted. The response is not written.
func Fail(c *gin.Context, status int, o Outcome, err error) {
	if o.Kind == "" {
		o.Kind = KindFromStatus(status)
	}

	if len(o.Fields) == 0 && o.Kind == KindValidation {
		o.Fields = ValidationFields(err)
	}

	SetOutcome(c, o)

	if status >= http.StatusInternalServerError && err != nil {
		_ = c.Error(err)
	}

	c.Abort()
}

// AddLogAttrs adds attributes to the request line of this request, for example usr.id or
// client.id once the caller is known. Groups with the same key are merged, so two calls may each
// add a member of "usr".
//
// Only internal identifiers belong there: never an e-mail address, a document number, a token
// or any other value taken from a request or response body.
//
// Parameters:
//   - c: the context of the request.
//   - attrs: the attributes. They must not repeat a standard attribute of the request line
//     (http.method, error.message, duration, ...).
func AddLogAttrs(c *gin.Context, attrs ...slog.Attr) {
	if len(attrs) == 0 {
		return
	}

	existing, _ := c.Get(logAttrsKey{})
	previous, _ := existing.([]slog.Attr)

	// A new slice each time: a copy of the context (c.Copy) must not share a backing array.
	merged := make([]slog.Attr, 0, len(previous)+len(attrs))
	merged = append(merged, previous...)
	merged = append(merged, attrs...)

	c.Set(logAttrsKey{}, merged)
}

// logAttrsOf returns the attributes added with AddLogAttrs.
func logAttrsOf(c *gin.Context) []slog.Attr {
	value, found := c.Get(logAttrsKey{})
	if !found {
		return nil
	}

	attrs, _ := value.([]slog.Attr)

	return attrs
}
