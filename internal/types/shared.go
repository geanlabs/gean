package types

import "reflect"

// CopyShared copies the fields that have the same name and type in both containers, given pointers to them. A field of
// the same name but another type is a container that has to be copied by itself.
func CopyShared(to, from any) {
	target, source := reflect.ValueOf(to).Elem(), reflect.ValueOf(from).Elem()
	for i := range target.NumField() {
		if field := source.FieldByName(target.Type().Field(i).Name); field.IsValid() && field.Type() == target.Field(i).Type() {
			target.Field(i).Set(field)
		}
	}
}
