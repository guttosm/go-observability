package logging

import (
	"context"
	"log/slog"
	"slices"
	"strings"
)

// RedactedValue is written in place of the value of a denied attribute.
const RedactedValue = "[REDACTED]"

// defaultDeniedKeys are the words that mark an attribute as holding a secret or personal data.
// See WithRedaction for how a key is matched against them. Only read, never changed.
var defaultDeniedKeys = []string{
	"password", "passwd", "secret", "token", "authorization", "cookie", "api_key", "apikey",
	"cpf", "email", "ssn", "card_number",
}

// safeSuffixes are the last words of keys that describe a secret without holding it: the hash of
// an address (email_hmac), the type of a token (token_type), a number of attempts
// (password_count).
var safeSuffixes = []string{"hmac", "id", "type", "count", "bytes", "ttl", "expires", "length"}

// isKeySeparator reports whether b separates the words of a key.
func isKeySeparator(b byte) bool { return b == '_' || b == '.' || b == '-' }

// redaction decides which keys are denied. It is built once and only read afterwards.
type redaction struct {
	// denied holds the deny words in lower case, by length: a part of a key is compared only
	// with the words of its own length, which are two or three.
	denied [][]string
	// starts marks the bytes a deny word starts with, in both cases: most words of most keys
	// are ruled out by their first letter.
	starts [256]bool
	// words is the most words one deny word has: two for "api_key".
	words int
	// allowed holds the keys that are never masked.
	allowed []string
}

// newRedaction returns the rules for the default deny words, extraDenied and the allowed keys.
func newRedaction(extraDenied, allowed []string) *redaction {
	rules := &redaction{allowed: allowed}

	for _, word := range slices.Concat(defaultDeniedKeys, extraDenied) {
		word = strings.ToLower(strings.TrimSpace(word))
		if word == "" {
			continue
		}

		for len(rules.denied) <= len(word) {
			rules.denied = append(rules.denied, nil)
		}

		if !slices.Contains(rules.denied[len(word)], word) {
			rules.denied[len(word)] = append(rules.denied[len(word)], word)
		}

		rules.starts[word[0]] = true
		rules.starts[strings.ToUpper(word[:1])[0]] = true
		rules.words = max(rules.words, 1+strings.Count(word, "_")+strings.Count(word, ".")+strings.Count(word, "-"))
	}

	return rules
}

// deniesKey reports whether the value of an attribute named key must be masked: the key holds a
// deny word as one of its words (or as a run of them, for "api_key"), it does not end with a
// safe suffix, and it is not allowed.
//
// It does not allocate: it runs for every attribute of every record.
func (r *redaction) deniesKey(key string) bool {
	if !r.holdsDenied(key) {
		return false
	}

	lastWord := 0

	for i := range len(key) {
		if isKeySeparator(key[i]) {
			lastWord = i + 1
		}
	}

	if isWord(safeSuffixes, key[lastWord:]) {
		return false
	}

	for _, allowed := range r.allowed {
		if strings.EqualFold(allowed, key) {
			return false
		}
	}

	return true
}

// holdsDenied reports whether a deny word starts at one of the words of key and ends at the end
// of a word.
func (r *redaction) holdsDenied(key string) bool {
	for start := 0; start < len(key); {
		end := start

		for words := 0; r.starts[key[start]] && words < r.words && end < len(key); words++ {
			if words > 0 {
				end++ // the separator between two words of one deny word
			}

			for end < len(key) && !isKeySeparator(key[end]) {
				end++
			}

			if candidate := key[start:end]; len(candidate) < len(r.denied) && isWord(r.denied[len(candidate)], candidate) {
				return true
			}
		}

		for start < len(key) && !isKeySeparator(key[start]) {
			start++
		}

		start++
	}

	return false
}

// isWord reports whether candidate is one of words, which are in lower case. The case of
// candidate does not matter, and neither does which separator it has between its words:
// "X-Api-Key" holds "api_key".
func isWord(words []string, candidate string) bool {
	for _, word := range words {
		if len(word) == len(candidate) && sameWord(word, candidate) {
			return true
		}
	}

	return false
}

// sameWord compares word, in lower case, with candidate, of the same length.
func sameWord(word, candidate string) bool {
	for i := range len(word) {
		w, c := word[i], candidate[i]

		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}

		if w != c && (!isKeySeparator(w) || !isKeySeparator(c)) {
			return false
		}
	}

	return true
}

// redactingHandler masks the value of every denied attribute before the record reaches the
// next handler. It is a guard, not a filter to rely on: it sees keys, not what a value holds,
// so a secret under an innocent key, inside a message, or inside a struct logged with slog.Any
// still gets through.
type redactingHandler struct {
	next  slog.Handler
	rules *redaction
	// masked is set once a group opened with WithGroup has a denied name: everything logged
	// under it is masked.
	masked bool
}

// Enabled reports whether the next handler writes records at level.
func (h *redactingHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

// Handle masks the denied attributes of the record, then passes it on. A record without any is
// passed on as it is, without a copy.
func (h *redactingHandler) Handle(ctx context.Context, record slog.Record) error {
	found := h.masked

	if !found {
		record.Attrs(func(attr slog.Attr) bool {
			found = h.holdsDenied(attr)
			return !found
		})
	}

	if !found {
		return h.next.Handle(ctx, record)
	}

	clean := slog.NewRecord(record.Time, record.Level, record.Message, record.PC)

	record.Attrs(func(attr slog.Attr) bool {
		clean.AddAttrs(h.redact(attr))
		return true
	})

	return h.next.Handle(ctx, clean)
}

// WithAttrs masks the denied attributes of a derived logger.
func (h *redactingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if h.masked || h.anyDenied(attrs) {
		clean := make([]slog.Attr, len(attrs))
		for i, attr := range attrs {
			clean[i] = h.redact(attr)
		}

		attrs = clean
	}

	return &redactingHandler{next: h.next.WithAttrs(attrs), rules: h.rules, masked: h.masked}
}

// anyDenied reports whether one of attrs, or an attribute inside one, has a denied key.
func (h *redactingHandler) anyDenied(attrs []slog.Attr) bool {
	for _, attr := range attrs {
		if h.holdsDenied(attr) {
			return true
		}
	}

	return false
}

// WithGroup keeps the guard on derived loggers. Under a group with a denied name, every
// attribute is masked.
func (h *redactingHandler) WithGroup(name string) slog.Handler {
	return &redactingHandler{next: h.next.WithGroup(name), rules: h.rules, masked: h.masked || h.rules.deniesKey(name)}
}

// holdsDenied reports whether attr, or an attribute inside it, has a denied key.
func (h *redactingHandler) holdsDenied(attr slog.Attr) bool {
	if h.rules.deniesKey(attr.Key) {
		return true
	}

	value := attr.Value
	if value.Kind() == slog.KindLogValuer {
		value = value.Resolve()
	}

	if value.Kind() != slog.KindGroup {
		return false
	}

	for _, member := range value.Group() {
		if h.holdsDenied(member) {
			return true
		}
	}

	return false
}

// redact returns attr with its value masked when its key is denied, and otherwise with the
// attributes inside it redacted.
func (h *redactingHandler) redact(attr slog.Attr) slog.Attr {
	if attr.Equal(slog.Attr{}) {
		return attr
	}

	if h.rules.deniesKey(attr.Key) {
		return slog.String(attr.Key, RedactedValue)
	}

	value := attr.Value.Resolve()

	if value.Kind() != slog.KindGroup {
		if h.masked {
			return slog.String(attr.Key, RedactedValue)
		}

		return slog.Attr{Key: attr.Key, Value: value}
	}

	// Under a denied WithGroup, a named group is masked whole; a group without a key is
	// inlined by slog, so its members are masked one by one.
	if h.masked && attr.Key != "" {
		return slog.String(attr.Key, RedactedValue)
	}

	members := value.Group()

	clean := make([]slog.Attr, len(members))
	for i, member := range members {
		clean[i] = h.redact(member)
	}

	return slog.Attr{Key: attr.Key, Value: slog.GroupValue(clean...)}
}
