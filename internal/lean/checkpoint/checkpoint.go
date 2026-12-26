// Package checkpoint gets the state that a node with an empty store starts from out of a node that the
// operator trusts.
package checkpoint

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/lean/genesis"
	"github.com/geanlabs/gean/internal/lean/types"
)

const (
	timeout = time.Minute
	// maxSize is far more than the state of a chain that has run for years.
	maxSize = 1 << 30
	// attempts is how many times to ask all servers, as they may be starting too.
	attempts = 5
)

// pause is how long to wait before the next attempt.
var pause = 5 * time.Second

// Fetch returns the finalized state of the first of some servers that has one of the network.
func Fetch(ctx context.Context, servers []string, network *genesis.Config) (*types.State, error) {
	for attempt := 1; ; attempt++ {
		var errs []error
		for _, server := range servers {
			state, err := fetch(ctx, server, network)
			if err == nil {
				return state, nil
			}
			errs = append(errs, err)
		}
		err := errors.Join(errs...)
		if attempt == attempts {
			return nil, err
		}
		logger.Warn(logger.Node, "fetch the checkpoint, attempt %d of %d: %v", attempt, attempts, err)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(pause):
		}
	}
}

func fetch(ctx context.Context, server string, network *genesis.Config) (*types.State, error) {
	base, err := url.Parse(server)
	if err != nil {
		return nil, errors.New("checkpoint URL is malformed")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, base.JoinPath("lean/v0/states/finalized").String(), nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/octet-stream")
	response, err := (&http.Client{Timeout: timeout}).Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answered %s", base.Host, response.Status)
	}
	encoded, err := io.ReadAll(io.LimitReader(response.Body, maxSize))
	if err != nil {
		return nil, err
	}
	state := new(types.State)
	if err := state.UnmarshalSSZ(encoded); err != nil {
		return nil, fmt.Errorf("state of %s: %w", base.Host, err)
	}
	if err := network.Check(state); err != nil {
		return nil, fmt.Errorf("%s: %w", base.Host, err)
	}
	return state, nil
}
