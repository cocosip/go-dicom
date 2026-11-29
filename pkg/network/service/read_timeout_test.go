// Copyright (c) 2026 go-dicom contributors.
// Licensed under the MIT License.

package service

import (
	"net"
	"testing"
	"time"
)

// TestDefaultReadTimeoutIsFinite verifies an established association has a
// finite idle read bound by default, while WithReadTimeout still overrides it
// (zero and negative disable it, matching the existing option contract).
func TestDefaultReadTimeoutIsFinite(t *testing.T) {
	cfg := defaultServiceConfig()
	if cfg.readTimeout != DefaultReadTimeout || cfg.readTimeout <= 0 {
		t.Fatalf("default readTimeout = %v, want %v", cfg.readTimeout, DefaultReadTimeout)
	}
	for _, disabled := range []time.Duration{0, -time.Second} {
		disabledCfg := defaultServiceConfig()
		WithReadTimeout(disabled)(disabledCfg)
		if disabledCfg.readTimeout != disabled {
			t.Fatalf("WithReadTimeout(%v) = %v", disabled, disabledCfg.readTimeout)
		}
	}
}

// TestRecvLoopIdleReadTimeoutClosesAssociation verifies the deadline is applied
// per PDU read: a peer that establishes an association and then stays silent
// makes the receive loop fail instead of leaving it blocked in io.ReadFull.
func TestRecvLoopIdleReadTimeoutClosesAssociation(t *testing.T) {
	const readTimeout = 40 * time.Millisecond

	clientConn, peerConn := net.Pipe()
	t.Cleanup(func() {
		_ = clientConn.Close()
		_ = peerConn.Close()
	})

	svc := acceptedService(t, clientConn, createTestAssociation(),
		WithAssociationRequestor(true),
		WithReadTimeout(readTimeout),
	)
	t.Cleanup(func() { _ = svc.Close() })
	if err := svc.Start(); err != nil {
		t.Fatalf("Start() error = %v", err)
	}

	select {
	case err := <-svc.Err():
		if err == nil {
			t.Fatal("Err() received nil, want the idle read timeout")
		}
	case <-time.After(20 * readTimeout):
		t.Fatal("idle established association was not closed by the read timeout")
	}
}
