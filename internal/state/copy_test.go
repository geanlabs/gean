package state

import (
	"reflect"
	"testing"

	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

func TestCopySharesNoSlice(t *testing.T) {
	t.Run("fulu", copySharesNoSlice[fulu.BeaconState])
	t.Run("gloas", copySharesNoSlice[gloas.BeaconState])
	t.Run("heze", copySharesNoSlice[heze.BeaconState])
	t.Run("izar", copySharesNoSlice[izar.BeaconState])
}

func copySharesNoSlice[S fulu.BeaconState | gloas.BeaconState | heze.BeaconState | izar.BeaconState](t *testing.T) {
	s := new(S)
	v := reflect.ValueOf(s).Elem()
	for i := range v.NumField() {
		if f := v.Field(i); f.Kind() == reflect.Slice {
			f.Set(reflect.MakeSlice(f.Type(), 1, 1))
		} else {
			fill(f)
		}
	}
	c := Copy(s)
	if !reflect.DeepEqual(s, c) {
		t.Fatal("the copy differs from the state")
	}
	w := reflect.ValueOf(c).Elem()
	for i := range v.NumField() {
		if v.Field(i).Kind() == reflect.Slice && v.Field(i).Pointer() == w.Field(i).Pointer() {
			t.Errorf("%s is shared", v.Type().Field(i).Name)
		}
	}
}

func TestShare(t *testing.T) {
	t.Run("fulu", sharesEqualLists[fulu.BeaconState])
	t.Run("gloas", sharesEqualLists[gloas.BeaconState])
	t.Run("heze", sharesEqualLists[heze.BeaconState])
	t.Run("izar", sharesEqualLists[izar.BeaconState])
}

func sharesEqualLists[S fulu.BeaconState | gloas.BeaconState | heze.BeaconState | izar.BeaconState](t *testing.T) {
	from := new(S)
	v := reflect.ValueOf(from).Elem()
	fields := []string{"Validators", "Balances", "InactivityScores", "PreviousEpochParticipation", "CurrentEpochParticipation"}
	if v.FieldByName("ValidatorPQRegistrations").IsValid() {
		fields = append(fields, "ValidatorPQRegistrations")
	}
	for _, name := range fields {
		f := v.FieldByName(name)
		f.Set(reflect.MakeSlice(f.Type(), 2, 2))
	}
	s := Copy(from)
	w := reflect.ValueOf(s).Elem()
	w.FieldByName("Balances").Index(1).SetUint(3)
	want := Copy(s)
	Share(s, from)
	if !reflect.DeepEqual(s, want) {
		t.Fatal("the state changed")
	}
	for _, name := range fields {
		shared := v.FieldByName(name).Pointer() == w.FieldByName(name).Pointer()
		if differs := name == "Balances"; shared == differs {
			t.Errorf("%s is shared: %t", name, shared)
		}
	}
}
