package state

import (
	"reflect"
	"slices"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

// Copy returns a state that the transition can change without changing s. It copies every list. The two share what the
// transition replaces but never writes into: what is inside a list's elements, the sync committees' keys, the latest
// bid's commitments and the latest payload's extra data.
func Copy[S fulu.BeaconState | gloas.BeaconState | heze.BeaconState | izar.BeaconState](s *S) *S {
	c := *s
	v := reflect.ValueOf(&c).Elem()
	for i := range v.NumField() {
		if f := v.Field(i); f.Kind() == reflect.Slice {
			f.Set(reflect.AppendSlice(f.Slice3(0, 0, 0), f))
		}
	}
	return &c
}

// Share makes s hold the lists of from that grow with the validators, where its own are the same. They are most of a
// state's memory, and few blocks change the largest. Neither state may be changed afterwards: only a Copy may.
func Share[S fulu.BeaconState | gloas.BeaconState | heze.BeaconState | izar.BeaconState](s, from *S) {
	v, w := reflect.ValueOf(s).Elem(), reflect.ValueOf(from).Elem()
	for i := range v.NumField() {
		switch list := v.Field(i).Addr().Interface().(type) {
		case *[]izar.Validator:
			share(list, w.Field(i))
		case *[]heze.Validator:
			share(list, w.Field(i))
		case *[]heze.ValidatorPQRegistration:
			share(list, w.Field(i))
		case *[]types.Gwei:
			share(list, w.Field(i))
		case *[]uint64:
			share(list, w.Field(i))
		case *[]types.ParticipationFlags:
			share(list, w.Field(i))
		}
	}
}

func share[T comparable](list *[]T, from reflect.Value) {
	if other := *from.Addr().Interface().(*[]T); slices.Equal(*list, other) {
		*list = other
	}
}
