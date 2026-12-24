// Package state loads the beacon state. gean runs only Izar, so the state is Izar's BeaconState, held
// as the generated container.
package state

import (
	"fmt"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// Decode reads an SSZ-encoded BeaconState sized by the network's preset. It refuses a state whose
// fork is not Izar.
func Decode(config *types.Config, data []byte) (*izar.BeaconState, error) {
	s := &izar.BeaconState{}
	if err := s.UnmarshalSSZDyn(config.SSZ(), data); err != nil {
		return nil, fmt.Errorf("state: %w", err)
	}
	if want := config.ForkVersion(types.Izar); s.Fork.CurrentVersion != want {
		return nil, fmt.Errorf("state: fork version %#x, not izar's %#x", s.Fork.CurrentVersion, want)
	}
	return s, nil
}
