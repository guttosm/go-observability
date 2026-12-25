// Package middleware holds the observability middleware of Gin services: tracing and HTTP
// metrics, the trace id response header, the correlation id, one log record per request, and
// panic recovery.
//
// Observability returns them all, in the order to register them:
//
//	router := gin.New()
//	router.Use(middleware.Observability(cfg.Service.Name, logger)...)
//
// Each one can also be registered alone. By default they use the OpenTelemetry globals that
// telemetry.Setup installs; the With* options inject other providers.
//
// # Why a request failed
//
// The request line says what was asked and what was answered. For it to also say why, the
// handler that answers an error records an Outcome: the code the client received, a kind, an
// optional reason, and the fields that were rejected.
//
//	var body signupRequest
//	if err := c.ShouldBindJSON(&body); err != nil {
//		middleware.Fail(c, http.StatusBadRequest, middleware.Outcome{Code: "invalid_request"}, err)
//		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
//		return
//	}
//
// The contract of an application is:
//
//   - Every failure calls Fail (or SetOutcome), whatever its status.
//   - c.Error is for failures of the service only, a status of 500 and above. otelgin marks the
//     server span as failed whenever c.Errors is not empty, whatever the status: a 400 or a 401
//     recorded with c.Error counts as an error of the service in APM. Fail does this by itself:
//     it calls c.Error only for a status of 500 and above.
//   - The application writes its own status and body. Fail and SetOutcome write nothing.
//
// # Names, never values
//
// Nothing this package logs is a value taken from a request or response body. A rejected field
// is logged as its name and the rule it broke ("password: min=8"), see ValidationFields. The
// shape of a request, with WithRequestShape, is the names of its fields and of its query
// parameters. The message of a bind error, which quotes what the client sent, is never logged
// for a client error. What the application adds is under the same rule: an Outcome holds codes
// and names the service defines, and AddLogAttrs takes internal identifiers only.
//
// A name is still something the client chose: a JSON key or a query parameter is logged as it
// was sent, sanitized and cut. An endpoint whose keys are themselves data (a map from document
// number to something) should not have the shape on.
//
// The path is the exception: http.url_details.path is a value of the request, logged as it was
// sent. Where a path holds personal data, give RequestLogger a WithPathSanitizer, such as
// MaskDigits. The server span of Tracing is not changed by it: its url.path and url.query
// attributes carry what the client sent.
package middleware
