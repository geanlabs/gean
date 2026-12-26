package reqresp

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
)

// Timeout bounds the opening of a stream, the reading of a request, and the writing
// of each response chunk. The reader of a response sets a deadline of its own: one
// that starts anew with each chunk lets a peer hold it up by sending them slowly.
const Timeout = 15 * time.Second

func ArmReadDeadline(s network.Stream) {
	_ = s.SetReadDeadline(time.Now().Add(Timeout))
}

func ArmWriteDeadline(s network.Stream) {
	_ = s.SetWriteDeadline(time.Now().Add(Timeout))
}

// IsStreamTimeout reports whether err is a read/write deadline expiry, so a stalled
// peer is attributed distinctly from other transport failures.
func IsStreamTimeout(err error) bool {
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// ReadChunk decodes one response frame of at most maxLen bytes, and when the stream's
// read deadline expires records that and returns a clear error.
func ReadChunk(r io.Reader, protocol string, context []byte, maxLen uint32) (byte, []byte, error) {
	code, data, err := DecodeResponse(r, context, maxLen)
	if err != nil && IsStreamTimeout(err) {
		OnTimeout(protocol, "read")
		return code, data, fmt.Errorf("%s: response is too slow: %w", protocol, err)
	}
	return code, data, err
}
