package logging

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"time"
)

// Keys of the attributes of Decision and DependencyFailure. As ErrorKey and its members, the
// first of each block is a group and the others are its members: evt.name, dependency.operation.
const (
	EventKey        = "evt"
	EventNameKey    = "name"
	EventOutcomeKey = "outcome"
	EventReasonKey  = "reason"

	DependencyKey          = "dependency"
	DependencyNameKey      = "name"
	DependencyOperationKey = "operation"

	// DurationKey is a duration in nanoseconds, as Datadog expects it.
	DurationKey = "duration"
)

// The values of evt.outcome. Decision accepts any other value and logs it at warn.
const (
	OutcomeSuccess = "success"
	OutcomeFailure = "failure"
	OutcomeDenied  = "denied"
)

// The values of error.kind that DependencyFailure writes instead of the Go type of the error.
const (
	// ErrorKindTimeout is a call that ran out of time: context.DeadlineExceeded or a network
	// timeout.
	ErrorKindTimeout = "timeout"
	// ErrorKindCanceled is a call whose context was canceled.
	ErrorKindCanceled = "canceled"
	// ErrorKindUnknown is a failure reported without an error.
	ErrorKindUnknown = "unknown"
)

// Decision writes one line saying what the service decided: a login refused, a transfer
// approved, a token revoked. It is how a request line that says "401" is explained by the line
// before it.
//
// The record has the group evt, the shape of the security events of user-service: evt.name,
// evt.outcome and evt.reason. Its message is "<name> <outcome>", or "<name> <outcome>
// (<reason>)". Its level is info when outcome is OutcomeSuccess and warn otherwise.
//
// Parameters:
//   - ctx: the context of the request, so the record carries the trace and correlation ids.
//   - logger: where the line is written.
//   - name: what was decided, as a stable name: "login", "transfer.approval".
//   - outcome: OutcomeSuccess, OutcomeFailure, OutcomeDenied, or a value of the application.
//   - reason: a short machine-readable reason, such as "account_locked"; left out when empty.
//     Never free text, and never a value taken from the request.
//   - attrs: more attributes, internal identifiers only (usr.id, client.id). An "evt" group
//     among them is merged with the one of the record.
func Decision(ctx context.Context, logger *slog.Logger, name, outcome, reason string, attrs ...slog.Attr) {
	level := slog.LevelWarn
	if outcome == OutcomeSuccess {
		level = slog.LevelInfo
	}

	if !logger.Enabled(ctx, level) {
		return
	}

	message := name + " " + outcome

	event := make([]slog.Attr, 0, 3)
	event = append(event, slog.String(EventNameKey, name), slog.String(EventOutcomeKey, outcome))

	if reason != "" {
		message += " (" + reason + ")"
		event = append(event, slog.String(EventReasonKey, reason))
	}

	record := make([]slog.Attr, 0, 1+len(attrs))
	record = append(record, slog.Attr{Key: EventKey, Value: slog.GroupValue(event...)})
	record = append(record, attrs...)

	logger.LogAttrs(ctx, level, message, MergeGroups(record)...)
}

// DependencyFailure writes one error line for a failed call to a dependency: a database, a
// broker, another service. Log it where the call is made, once; the request line then names
// the kind of the failure and this line names the dependency.
//
// The record has dependency.name, dependency.operation, duration (nanoseconds, as on the
// request line), error.kind and error.message. Its message is "<dependency> <operation>
// <kind>".
//
// Parameters:
//   - ctx: the context of the call, so the record carries the trace and correlation ids.
//   - logger: where the line is written.
//   - dependency: the name of the dependency: "postgres", "ledger-service".
//   - operation: what was asked of it, as a stable name: "insert_user", "GET /accounts/:id".
//     Never a statement or a URL with its values.
//   - elapsed: how long the call took.
//   - err: why it failed. Its message is logged as error.message, so it must not be built from
//     values of the request.
//   - attrs: more attributes, internal identifiers only. "dependency" and "error" groups among
//     them are merged with the ones of the record.
//
// Behavior:
//   - error.kind is ErrorKindTimeout for context.DeadlineExceeded and for network timeouts,
//     ErrorKindCanceled for context.Canceled, ErrorKindUnknown for a nil error, and otherwise
//     the Go type of the error, as Err writes it.
func DependencyFailure(ctx context.Context, logger *slog.Logger, dependency, operation string, elapsed time.Duration, err error, attrs ...slog.Attr) {
	if !logger.Enabled(ctx, slog.LevelError) {
		return
	}

	kind := failureKind(err)

	failure := make([]slog.Attr, 0, 2)
	if err != nil {
		failure = append(failure, slog.String(ErrorMessageKey, err.Error()))
	}

	failure = append(failure, slog.String(ErrorKindKey, kind))

	record := make([]slog.Attr, 0, 3+len(attrs))
	record = append(record,
		slog.Group(DependencyKey, slog.String(DependencyNameKey, dependency), slog.String(DependencyOperationKey, operation)),
		slog.Int64(DurationKey, elapsed.Nanoseconds()),
		slog.Attr{Key: ErrorKey, Value: slog.GroupValue(failure...)},
	)
	record = append(record, attrs...)

	logger.LogAttrs(ctx, slog.LevelError, dependency+" "+operation+" "+kind, MergeGroups(record)...)
}

// failureKind returns the error.kind of a failed call, see DependencyFailure.
func failureKind(err error) string {
	var network net.Error

	switch {
	case err == nil:
		return ErrorKindUnknown
	case errors.Is(err, context.DeadlineExceeded):
		return ErrorKindTimeout
	case errors.Is(err, context.Canceled):
		return ErrorKindCanceled
	case errors.As(err, &network) && network.Timeout():
		return ErrorKindTimeout
	default:
		return fmt.Sprintf("%T", err)
	}
}

// MergeGroups merges the groups of attrs that share a key into the first of them, members in
// order, so a record never has the same key twice: slog writes both, and what reads the log
// keeps only one. Attributes that are not groups are left as they are.
//
// Parameters:
//   - attrs: the attributes of one record. The slice is reused for the result.
//
// Returns:
//   - []slog.Attr: attrs with each group key once.
func MergeGroups(attrs []slog.Attr) []slog.Attr {
	merged := attrs[:0]

	for _, attr := range attrs {
		if attr.Value.Kind() != slog.KindGroup {
			merged = append(merged, attr)
			continue
		}

		first := -1

		for i := range merged {
			if merged[i].Key == attr.Key && merged[i].Value.Kind() == slog.KindGroup {
				first = i
				break
			}
		}

		if first < 0 {
			merged = append(merged, attr)
			continue
		}

		members, added := merged[first].Value.Group(), attr.Value.Group()

		joined := make([]slog.Attr, 0, len(members)+len(added))
		joined = append(joined, members...)
		joined = append(joined, added...)

		merged[first].Value = slog.GroupValue(MergeGroups(joined)...)
	}

	return merged
}
