package reqresp

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"testing/iotest"
)

// A deadline expiry is reported with a clear, timeout-classified error so
// the caller can rotate peers instead of hanging.
func TestReadReqRespChunkWrapsTimeout(t *testing.T) {
	_, _, err := ReadChunk(iotest.ErrReader(os.ErrDeadlineExceeded), "blocks_by_root", nil, MaxPayloadSize)
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("timeout not preserved through wrapping: %v", err)
	}
	if !strings.Contains(err.Error(), "too slow") || !strings.Contains(err.Error(), "blocks_by_root") {
		t.Fatalf("error should name the protocol and the timeout: %v", err)
	}
}

// A non-timeout transport error passes through unchanged, not misattributed to a slow peer.
func TestReadReqRespChunkPassesThroughNonTimeout(t *testing.T) {
	_, _, err := ReadChunk(iotest.ErrReader(io.ErrUnexpectedEOF), "test", nil, MaxPayloadSize)
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), "too slow") {
		t.Fatalf("non-timeout error misreported as a timeout: %v", err)
	}
}

type timeoutError struct{}

func (timeoutError) Error() string   { return "i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

func TestIsStreamTimeout(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"deadline exceeded", os.ErrDeadlineExceeded, true},
		{"wrapped deadline", fmt.Errorf("read: %w", os.ErrDeadlineExceeded), true},
		{"net timeout", fmt.Errorf("read: %w", timeoutError{}), true},
		{"eof", io.EOF, false},
		{"nil", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsStreamTimeout(tc.err); got != tc.want {
				t.Fatalf("IsStreamTimeout(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
