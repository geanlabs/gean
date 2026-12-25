// Package specjson writes consensus containers as the Beacon API has them in JSON: fields by their spec
// names, numbers as decimal strings, and bytes and bit fields as 0x and hex.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/ssz/simple-serialize.md#json-mapping
package specjson

import (
	"encoding/hex"
	"fmt"
	"math/big"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"unicode"

	"github.com/geanlabs/gean/internal/types"
)

// Marshal returns a container, or a pointer to one, in JSON.
func Marshal(container any) ([]byte, error) {
	return appendValue(nil, reflect.ValueOf(container))
}

var (
	byteType    = reflect.TypeFor[byte]()
	uint256Type = reflect.TypeFor[types.Uint256]()
)

func appendValue(out []byte, v reflect.Value) ([]byte, error) {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return nil, fmt.Errorf("nil %s", v.Type())
		}
		return appendValue(out, v.Elem())
	case reflect.Bool:
		return strconv.AppendBool(out, v.Bool()), nil
	case reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		out = append(out, '"')
		out = strconv.AppendUint(out, v.Uint(), 10)
		return append(out, '"'), nil
	case reflect.Slice, reflect.Array:
		// Other types made of a byte, such as participation flags, are numbers.
		if v.Type().Elem() == byteType {
			return appendBytes(out, v), nil
		}
		out = append(out, '[')
		for i := range v.Len() {
			if i > 0 {
				out = append(out, ',')
			}
			var err error
			if out, err = appendValue(out, v.Index(i)); err != nil {
				return nil, err
			}
		}
		return append(out, ']'), nil
	case reflect.Struct:
		out = append(out, '{')
		for i, name := range fieldNames(v.Type()) {
			if i > 0 {
				out = append(out, ',')
			}
			out = append(out, '"')
			out = append(out, name...)
			out = append(out, `":`...)
			var err error
			if out, err = appendValue(out, v.Field(i)); err != nil {
				return nil, err
			}
		}
		return append(out, '}'), nil
	default:
		return nil, fmt.Errorf("%s has no JSON form", v.Type())
	}
}

func appendBytes(out []byte, v reflect.Value) []byte {
	var b []byte
	if v.Kind() == reflect.Slice || v.CanAddr() {
		b = v.Bytes()
	} else {
		b = make([]byte, v.Len())
		reflect.Copy(reflect.ValueOf(b), v)
	}
	out = append(out, '"')
	if v.Type() == uint256Type {
		b = slices.Clone(b)
		slices.Reverse(b)
		out = new(big.Int).SetBytes(b).Append(out, 10)
	} else {
		out = append(out, "0x"...)
		out = hex.AppendEncode(out, b)
	}
	return append(out, '"')
}

var names sync.Map

// fieldNames returns the spec's names of a container's fields.
func fieldNames(t reflect.Type) []string {
	if found, ok := names.Load(t); ok {
		return found.([]string)
	}
	list := make([]string, t.NumField())
	for i := range list {
		list[i] = specName(t.Field(i).Name)
	}
	names.Store(t, list)
	return list
}

// specName turns a Go name such as BlobKZGCommitments into blob_kzg_commitments.
func specName(name string) string {
	runes := []rune(name)
	var out []rune
	for i, r := range runes {
		if i > 0 {
			last := runes[i-1]
			startsWord := unicode.IsUpper(r) && (!unicode.IsUpper(last) || i+1 < len(runes) && unicode.IsLower(runes[i+1]))
			if startsWord || unicode.IsDigit(r) && !unicode.IsDigit(last) {
				out = append(out, '_')
			}
		}
		out = append(out, unicode.ToLower(r))
	}
	return string(out)
}
