package middleware

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/gin-gonic/gin/binding"
	"github.com/go-playground/validator/v10"
)

// MaxValidationFields is the most field and rule pairs ValidationFields returns: a body with
// thousands of invalid items must not become a log line of that size.
const MaxValidationFields = 32

// The field and the rules of a body that could not be decoded at all.
const (
	// BodyField names the request body itself, when no single field is at fault.
	BodyField = "body"

	// RuleType is the rule of a field holding a value of the wrong JSON type.
	RuleType = "type"
	// RuleMalformedJSON is the rule of a body that is not valid JSON, or is cut short.
	RuleMalformedJSON = "malformed_json"
	// RuleEmpty is the rule of an empty body.
	RuleEmpty = "empty"
	// RuleTooLarge is the rule of a body over the limit of http.MaxBytesReader.
	RuleTooLarge = "too_large"
)

// ValidationFields turns a bind or validation error into field and rule pairs. It never returns
// a rejected value: the rule comes from the binding tag and the field name from the struct (see
// UseJSONFieldNames). The message of the error, which often quotes the request, is not used.
//
// Parameters:
//   - err: the error of c.ShouldBindJSON and the like, wrapped or not. It may be nil.
//
// Returns:
//   - []FieldError: the pairs, without duplicates, at most MaxValidationFields; nil when err is
//     not a bind or validation error.
//
// Bind bodies to structs. A body bound to a map has no field names of its own: its keys are
// data. One case cannot be told apart here: from Go 1.27 on, encoding/json reports a value of
// the wrong type in a body bound to a named map type (type Limits map[string]int) the way it
// does for a struct, so the key is taken for a field name when it looks like one. Give Fail the
// Fields yourself for such a body.
//
// Behavior:
//   - validator.ValidationErrors: one pair per field. Field is the path without the name of the
//     root struct ("address.zip"); the element of a slice or a map is written "[]", never its
//     index or its key ("items[].price"), because the key of a map comes from the request. Rule
//     is the tag, with its parameter when it has one ("min=8").
//   - *json.UnmarshalTypeError: the top-level field with RuleType ("address" for a wrong type
//     anywhere under address), or BodyField when the body itself has the wrong type or is
//     bound to an unnamed map or slice. The rest of the path is dropped: from Go 1.27 on,
//     encoding/json reports the path as the client sent it, keys of maps included.
//   - *json.SyntaxError and io.ErrUnexpectedEOF: BodyField with RuleMalformedJSON.
//   - io.EOF: BodyField with RuleEmpty.
//   - *http.MaxBytesError: BodyField with RuleTooLarge.
func ValidationFields(err error) []FieldError {
	if err == nil {
		return nil
	}

	var (
		invalid   validator.ValidationErrors
		items     binding.SliceValidationError
		tooLarge  *http.MaxBytesError
		wrongType *json.UnmarshalTypeError
		syntax    *json.SyntaxError
	)

	switch {
	case errors.As(err, &invalid):
		return appendInvalid(nil, "", invalid)
	case errors.As(err, &items):
		return sliceFields(items)
	case errors.As(err, &tooLarge):
		return []FieldError{{Field: BodyField, Rule: RuleTooLarge}}
	case errors.As(err, &wrongType):
		return []FieldError{{Field: typeErrorField(wrongType), Rule: RuleType}}
	case errors.As(err, &syntax), errors.Is(err, io.ErrUnexpectedEOF):
		return []FieldError{{Field: BodyField, Rule: RuleMalformedJSON}}
	case errors.Is(err, io.EOF):
		return []FieldError{{Field: BodyField, Rule: RuleEmpty}}
	default:
		return nil
	}
}

// typeErrorField returns the top-level field of a value of the wrong JSON type, or BodyField.
//
// What encoding/json puts in Field depends on the Go version: up to Go 1.26 the names of the
// struct tags on the way to the value; from Go 1.27 on the path in the body as the client sent
// it, with the indexes of arrays and the keys of maps. Only the first element can be trusted to
// be a name, and only under a named root type, which is a struct in practice: there it matched
// a declared field. It is still refused when it does not look like a field name.
func typeErrorField(wrongType *json.UnmarshalTypeError) string {
	name, _, _ := strings.Cut(wrongType.Field, ".")
	if wrongType.Struct == "" || !looksLikeFieldName(name) {
		return BodyField
	}

	return name
}

// looksLikeFieldName reports whether name could be the name of a JSON field: letters, digits,
// "_" and "-", not only digits, and no longer than a logged name.
func looksLikeFieldName(name string) bool {
	if name == "" || len(name) > DefaultShapeMaxNameLength {
		return false
	}

	onlyDigits := true

	for i := range len(name) {
		b := name[i]
		if !isNameByte(b) || b == '.' {
			return false
		}

		onlyDigits = onlyDigits && isDigit(b)
	}

	return !onlyDigits
}

// sliceFields returns the pairs of a body that is an array of structs: gin validates each item
// and collects their errors.
func sliceFields(items binding.SliceValidationError) []FieldError {
	var fields []FieldError

	for _, item := range items {
		var invalid validator.ValidationErrors
		if errors.As(item, &invalid) {
			fields = appendInvalid(fields, "[].", invalid)
		}
	}

	return fields
}

// appendInvalid appends the pair of each validation error to fields, with prefix before the
// field name, skipping duplicates and stopping at MaxValidationFields.
func appendInvalid(fields []FieldError, prefix string, invalid validator.ValidationErrors) []FieldError {
	for _, fieldError := range invalid {
		if len(fields) >= MaxValidationFields {
			break
		}

		pair := FieldError{Field: prefix + fieldPath(fieldError), Rule: fieldError.Tag()}
		if param := fieldError.Param(); param != "" {
			pair.Rule += "=" + param
		}

		if !slices.Contains(fields, pair) {
			fields = append(fields, pair)
		}
	}

	return fields
}

// fieldPath returns the path of the field of a validation error without the root struct.
//
// The namespace of the validator writes the element of a slice as "items[3]" and the element of
// a map as "labels[key]", where key is what the client sent. Nothing after the first "[" can be
// told apart from a key, so the path is cut there: "items[].price" keeps the names that come
// from the struct (the path to the collection and the field at fault) and drops the rest.
func fieldPath(fieldError validator.FieldError) string {
	leaf, _, leafIsElement := strings.Cut(fieldError.Field(), "[")

	_, path, nested := strings.Cut(fieldError.Namespace(), ".")
	if !nested {
		path = leaf
	}

	collection, _, inCollection := strings.Cut(path, "[")

	switch {
	case !inCollection && path != "":
		return path
	case !inCollection:
		return BodyField
	case leafIsElement:
		return collection + "[]"
	default:
		return collection + "[]." + leaf
	}
}

// UseJSONFieldNames makes gin's validator report the names the client sent, so that the Field of
// a FieldError is "first_name" and not the name of the Go field ("FirstName"). The name of a
// field is the first of:
//   - its json tag, for a struct bound from a JSON body;
//   - its form tag, for a struct bound from a form or from the query;
//   - the name of the Go field.
//
// A tag that is empty or "-" is skipped. A field with both tags is named by its json tag,
// whatever it was bound from.
//
// Call it once at start, before the server accepts requests: it changes the validator shared by
// the whole process, and structs validated before the call keep the Go names. It does nothing
// when binding.Validator was replaced by a validator that is not go-playground's.
func UseJSONFieldNames() {
	engine, ok := binding.Validator.Engine().(*validator.Validate)
	if !ok {
		return
	}

	engine.RegisterTagNameFunc(clientFieldName)
}

// clientFieldName returns the name the client gives field: its json tag, else its form tag. It
// returns "" when it has neither, and the validator then keeps the name of the Go field.
func clientFieldName(field reflect.StructField) string {
	for _, tag := range [...]string{"json", "form"} {
		name, _, _ := strings.Cut(field.Tag.Get(tag), ",")
		if name != "" && name != "-" {
			return name
		}
	}

	return ""
}
