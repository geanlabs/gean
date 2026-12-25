package state

import (
	"reflect"
	"testing"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// A field added to the state must be copied too, so this finds the slices by reflection.
func TestCopySharesNoSlice(t *testing.T) {
	s := &izar.BeaconState{}
	v := reflect.ValueOf(s).Elem()
	for i := range v.NumField() {
		if f := v.Field(i); f.Kind() == reflect.Slice {
			f.Set(reflect.MakeSlice(f.Type(), 1, 1))
		}
	}
	s.Slot = types.Slot(3)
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
