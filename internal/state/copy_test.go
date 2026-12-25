package state

import (
	"reflect"
	"testing"

	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

func TestCopySharesNoSlice(t *testing.T) {
	t.Run("gloas", copySharesNoSlice[gloas.BeaconState])
	t.Run("heze", copySharesNoSlice[heze.BeaconState])
	t.Run("izar", copySharesNoSlice[izar.BeaconState])
}

func copySharesNoSlice[S gloas.BeaconState | heze.BeaconState | izar.BeaconState](t *testing.T) {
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
