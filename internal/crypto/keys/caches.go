package keys

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// A network publishes the caches of its keys, as eth2-val-tools pq-keys writes them: a file each for
// the XMSS and the VRF keys, with a record for every account at account * record size. The account is
// the last index of a keystore's path, which on the devnets is the validator index. A record holds no
// secret, and is checked against the public key or root it leads to.

// xmssRecord is the size of a cache of an XMSS key over leaves: the range, then the nodes of level 10
// of the tree above it.
func xmssRecord(leaves Range) int {
	return 8 + 20*int(leaves.Last>>10-leaves.First>>10+1)
}

// vrfRecord is the size of the root and the cache of a VRF key over slots. The cache is the range,
// then the layer of the tree at half the height of the smallest subtree that holds the range.
func vrfRecord(slots Range) int {
	height := (bits.Len32(slots.Last-slots.First) + 1) / 2
	return 40 + 8 + 40*int(slots.Last>>height-slots.First>>height+1)
}

// keystoreAccount returns the account in a keystore's ERC-8517 path, m/5326/3600/<chain ID>/0/<account>.
func keystoreAccount(keystore []byte) (uint32, bool) {
	var k struct {
		Path string `json:"path"`
	}
	if json.Unmarshal(keystore, &k) != nil {
		return 0, false
	}
	parts := strings.Split(k.Path, "/")
	if len(parts) != 6 || parts[0] != "m" || parts[1] != "5326" || parts[2] != "3600" || parts[4] != "0" {
		return 0, false
	}
	n, err := strconv.ParseUint(parts[5], 10, 32)
	return uint32(n), err == nil
}

var httpClient = &http.Client{Timeout: 30 * time.Second}

var errNoRecord = errors.New("no record of the account")

// record returns an account's record in the file at location, a path or a file, http or https URL.
func record(ctx context.Context, location string, account uint32, size int) ([]byte, error) {
	start := int64(account) * int64(size)
	data := make([]byte, size)
	if !strings.HasPrefix(location, "http://") && !strings.HasPrefix(location, "https://") {
		f, err := os.Open(strings.TrimPrefix(location, "file://"))
		if err != nil {
			return nil, err
		}
		defer f.Close()
		if _, err := f.ReadAt(data, start); errors.Is(err, io.EOF) {
			return nil, errNoRecord
		} else if err != nil {
			return nil, err
		}
		return data, nil
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, location, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, start+int64(size)-1))
	// A compressed answer would not be the bytes of the range.
	request.Header.Set("Accept-Encoding", "identity")
	response, err := httpClient.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusRequestedRangeNotSatisfiable:
		return nil, errNoRecord
	case http.StatusPartialContent:
	default:
		return nil, fmt.Errorf("%s: %s, want %s", location, response.Status, http.StatusText(http.StatusPartialContent))
	}
	if want := fmt.Sprintf("bytes %d-%d/", start, start+int64(size)-1); !strings.HasPrefix(response.Header.Get("Content-Range"), want) {
		return nil, errNoRecord
	}
	if _, err := io.ReadFull(response.Body, data); err != nil {
		return nil, fmt.Errorf("%s: %w", location, err)
	}
	return data, nil
}
