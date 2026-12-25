//go:build spectests

package forkchoice

import "github.com/geanlabs/gean/internal/types/izar"

// SetFinalized overrides the finalized checkpoint, as some reference tests ask.
func (s *Store) SetFinalized(checkpoint izar.Checkpoint) { s.finalized, s.head = checkpoint, nil }
