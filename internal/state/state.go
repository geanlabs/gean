// Package state loads the beacon state. gean runs only PQ, so the state is PQ's BeaconState, held
// as the generated container.
package state

import (
	"fmt"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/pq"
)

// Decode reads an SSZ-encoded BeaconState sized by the network's preset. It refuses a state whose
// fork is not PQ.
func Decode(config *types.Config, data []byte) (*pq.BeaconState, error) {
	s := &pq.BeaconState{}
	if err := s.UnmarshalSSZDyn(config.SSZ(), data); err != nil {
		return nil, fmt.Errorf("state: %w", err)
	}
	if want := config.ForkVersion(types.PQ); s.Fork.CurrentVersion != want {
		return nil, fmt.Errorf("state: fork version %#x, not pq's %#x", s.Fork.CurrentVersion, want)
	}
	return s, nil
}
