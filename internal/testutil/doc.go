// Package testutil holds what the tests share: OpenTelemetry providers private to one test, so
// tests never touch the globals and can run in parallel, and the Apache Kafka container of the
// integration tests.
package testutil
