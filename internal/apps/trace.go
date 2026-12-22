package apps

import (
	"context"
	"crypto/rand"
	"encoding/hex"
)

// The headers of Trebi on a request to a service. The listener drops each X-Trebi- header from outside.
const (
	trebiHeaders = "X-Trebi-"
	traceHeader  = trebiHeaders + "Trace"
	detailHeader = trebiHeaders + "Detail"
	// The headers that name the viewer.
	personHeader = trebiHeaders + "Person"
	roleHeader   = trebiHeaders + "Role"
	viewerHeader = trebiHeaders + "Viewer"
	viaHeader    = trebiHeaders + "Via"
	shellHeader  = trebiHeaders + "Shell"
)

type traceKey struct{}

// NewTrace makes the id that joins the log lines of one request.
func NewTrace() string {
	var b [8]byte
	_, _ = rand.Read(b[:]) // crypto/rand does not fail
	return "tr_" + hex.EncodeToString(b[:])
}

// WithTrace puts the trace t in ctx.
func WithTrace(ctx context.Context, t string) context.Context {
	return context.WithValue(ctx, traceKey{}, t)
}

// TraceFrom is the trace of ctx, or "".
func TraceFrom(ctx context.Context) string {
	t, _ := ctx.Value(traceKey{}).(string)
	return t
}
