package cloudlink

import (
	"context"
	"time"
)

const (
	shareBodyCap   = 4 << 20 // one share call or result
	shareSlotCount = 8
	shareTimeout   = 60 * time.Second
)

// ShareSink answers one live call of a hosted share viewer. api.Server implements it.
type ShareSink interface {
	ServeShareCall(ctx context.Context, f ShareCall) ShareResult
}

// WithShares wires the sink for live calls of hosted shares.
func (s *Service) WithShares(sink ShareSink) *Service {
	s.mu.Lock()
	s.shares = sink
	s.mu.Unlock()
	return s
}

func (s *Service) shareSink() ShareSink {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.shares
}

// handleShare answers one share call. It runs off the read loop, so a slow
// call does not stop heartbeats.
func (sk *socket) handleShare(ctx context.Context, f ShareCall) {
	res := sk.serveShare(ctx, f)
	res.V, res.Type, res.ID = ContractV, "share_result", f.ID
	if err := sk.writeFrame(res); err != nil {
		sk.svc.log.Warn("cloudlink.share", "id", f.ID, "err", err)
	}
}

func shareFault(status, code, msg string) ShareResult {
	return ShareResult{Status: status, Error: &ShareError{Code: code, Message: msg}}
}

func (sk *socket) serveShare(ctx context.Context, f ShareCall) ShareResult {
	sink := sk.svc.shareSink()
	if sink == nil {
		return shareFault(ShareRefused, "off", "Sharing is off on this machine.")
	}
	if len(f.Call) > shareBodyCap {
		return shareFault(ShareFailed, "too_large", "The request is too large.")
	}
	select {
	case sk.shareSlots <- struct{}{}:
		defer func() { <-sk.shareSlots }()
	default:
		return shareFault(ShareBusy, "busy", "This machine is busy. Try again.")
	}
	ctx, cancel := context.WithTimeout(ctx, shareTimeout)
	defer cancel()
	done := make(chan ShareResult, 1)
	// Stop condition: the sink returns; ctx ends only stops the wait.
	go func() { done <- sink.ServeShareCall(ctx, f) }()
	var res ShareResult
	select {
	case res = <-done:
	case <-ctx.Done():
		return shareFault(ShareFailed, "timeout", "The call took too long.")
	}
	if len(res.Result) > shareBodyCap {
		return shareFault(ShareFailed, "too_large", "The reply is too large.")
	}
	return res
}
