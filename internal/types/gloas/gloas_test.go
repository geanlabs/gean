package gloas

import (
	"reflect"
	"slices"
	"testing"

	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

// A field that one container has and the other lacks, or has with another type, is not copied. These are all there are.
func TestSharedFields(t *testing.T) {
	for _, tt := range []struct {
		gloas, later         reflect.Type
		onlyGloas, onlyLater []string
	}{
		{
			reflect.TypeFor[BeaconState](), reflect.TypeFor[heze.BeaconState](),
			[]string{"Eth1Data", "Eth1DataVotes", "Eth1DepositIndex", "DepositRequestsStartIndex"},
			[]string{"ValidatorPQRegistrations", "BuilderPQRegistrations"},
		},
		// The body and the requests are copied by themselves.
		{reflect.TypeFor[BeaconBlock](), reflect.TypeFor[heze.BeaconBlock](), []string{"Body"}, []string{"Body"}},
		{
			reflect.TypeFor[BeaconBlockBody](), reflect.TypeFor[heze.BeaconBlockBody](),
			[]string{"Eth1Data", "Deposits", "ParentExecutionRequests"}, []string{"ParentExecutionRequests"},
		},
		{
			reflect.TypeFor[ExecutionRequests](), reflect.TypeFor[izar.ExecutionRequests](),
			nil, []string{"ValidatorPQRegistrations", "BuilderPQRegistrations"},
		},
	} {
		if got := notShared(tt.gloas, tt.later); !slices.Equal(got, tt.onlyGloas) {
			t.Errorf("%s: only Gloas has %v, want %v", tt.gloas, got, tt.onlyGloas)
		}
		if got := notShared(tt.later, tt.gloas); !slices.Equal(got, tt.onlyLater) {
			t.Errorf("%s: only the later fork has %v, want %v", tt.later, got, tt.onlyLater)
		}
	}
}

func notShared(of, with reflect.Type) []string {
	var names []string
	for i := range of.NumField() {
		if field, ok := with.FieldByName(of.Field(i).Name); !ok || field.Type != of.Field(i).Type {
			names = append(names, of.Field(i).Name)
		}
	}
	return names
}

func TestSetHeze(t *testing.T) {
	s := &BeaconState{Slot: 1, Eth1DepositIndex: 5}
	h := s.Heze()
	h.Slot = 2
	if s.SetHeze(h); s.Slot != 2 || s.Eth1DepositIndex != 5 {
		t.Errorf("slot %d and deposit index %d, want 2 and 5", s.Slot, s.Eth1DepositIndex)
	}
}

func TestCheckLimits(t *testing.T) {
	if err := (&BeaconBlockBody{}).CheckLimits(); err != nil {
		t.Error(err)
	}
	if err := (&BeaconBlockBody{Deposits: make([]Deposit, 1)}).CheckLimits(); err == nil {
		t.Error("a body may have no deposit")
	}
}
