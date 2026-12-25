package state

import (
	"reflect"

	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

// Copy returns a state that the transition can change without changing s. It copies every list. The two share what the
// transition replaces but never writes into: what is inside a list's elements, the sync committees' keys and the latest
// bid's commitments.
func Copy[S gloas.BeaconState | heze.BeaconState | izar.BeaconState](s *S) *S {
	c := *s
	v := reflect.ValueOf(&c).Elem()
	for i := range v.NumField() {
		if f := v.Field(i); f.Kind() == reflect.Slice {
			f.Set(reflect.AppendSlice(f.Slice3(0, 0, 0), f))
		}
	}
	return &c
}
