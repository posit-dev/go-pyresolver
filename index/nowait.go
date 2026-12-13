// SPDX-License-Identifier: Apache-2.0 OR MIT

package index

import (
	"context"
	"errors"
)

// ErrWouldWait is what Metadata returns under WithNoWait for a record the index
// does not hold yet. It says nothing about the version: a later call without
// WithNoWait may well succeed. It is deliberately not ErrMetadataUnavailable.
var ErrWouldWait = errors.New("metadata would need a wait")

type noWaitKey struct{}

// WithNoWait marks ctx so that Metadata answers only from what the index already
// holds. The provider sets it on reads that are an optimisation and whose answer
// the solve does not need (see provider/depender.go).
//
// An index whose Metadata can wait on a remote service must check NoWait and,
// when the record is not at hand, return an error wrapping ErrWouldWait without
// waiting. Two rules keep that sound:
//
//   - A call under WithNoWait returns either exactly what a waiting call would,
//     or an error. Never a stand-in record: the provider memoizes what it reads.
//   - ErrWouldWait is never remembered as the version's answer, by the index or
//     by a wrapper around it.
//
// An index that never waits can ignore the mark.
func WithNoWait(ctx context.Context) context.Context {
	return context.WithValue(ctx, noWaitKey{}, true)
}

// NoWait reports whether ctx was marked by WithNoWait.
func NoWait(ctx context.Context) bool {
	on, _ := ctx.Value(noWaitKey{}).(bool)
	return on
}
