// Package specjson writes and reads consensus containers as the Beacon API has them in JSON: fields by their spec
// names, numbers as decimal strings, and bytes and bit fields as 0x and hex.
//
// https://github.com/ethereum/ssz-specs/blob/5afa97f4228c851bb6183a638a40318178f57451/packages/testing/src/ssz_testing/fixtures_readme.md#how-value-is-written
package specjson

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"reflect"
	"slices"
	"strconv"
	"strings"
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

// specName turns a Go name such as BlobKZGCommitments into blob_kzg_commitments. A number is a word, but not that of Eth1.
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
	return strings.ReplaceAll(string(out), "eth_1", "eth1")
}

// Unmarshal reads a container from its JSON into a pointer to one. Every field has to be there, and
// others are ignored. It does not check the limits of lists.
func Unmarshal(data []byte, container any) error {
	return readValue(data, reflect.ValueOf(container).Elem())
}

func readValue(data []byte, v reflect.Value) error {
	switch v.Kind() {
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		return readValue(data, v.Elem())
	case reflect.Bool:
		var b *bool
		if err := json.Unmarshal(data, &b); err != nil || b == nil {
			return fmt.Errorf("%.40s is not true or false", data)
		}
		v.SetBool(*b)
		return nil
	case reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		var text string
		if err := json.Unmarshal(data, &text); err != nil {
			return fmt.Errorf("%.40s is not a number in a string", data)
		}
		n, err := strconv.ParseUint(text, 10, v.Type().Bits())
		if err != nil {
			return err
		}
		v.SetUint(n)
		return nil
	case reflect.Slice, reflect.Array:
		if v.Type().Elem() == byteType {
			return readBytes(data, v)
		}
		var items []json.RawMessage
		if err := json.Unmarshal(data, &items); err != nil || items == nil {
			return fmt.Errorf("%.40s is not a list", data)
		}
		if v.Kind() == reflect.Slice {
			v.Set(reflect.MakeSlice(v.Type(), len(items), len(items)))
		} else if len(items) != v.Len() {
			return fmt.Errorf("a list of %d, want %d", len(items), v.Len())
		}
		for i, item := range items {
			if err := readValue(item, v.Index(i)); err != nil {
				return fmt.Errorf("%d: %w", i, err)
			}
		}
		return nil
	case reflect.Struct:
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(data, &fields); err != nil {
			return fmt.Errorf("%.40s is not an object", data)
		}
		for i, name := range fieldNames(v.Type()) {
			field, ok := fields[name]
			if !ok {
				return fmt.Errorf("%s is missing", name)
			}
			if err := readValue(field, v.Field(i)); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
		return nil
	default:
		return fmt.Errorf("%s has no JSON form", v.Type())
	}
}

func readBytes(data []byte, v reflect.Value) error {
	var text string
	if err := json.Unmarshal(data, &text); err != nil {
		return fmt.Errorf("%.40s is not a string", data)
	}
	if v.Type() == uint256Type {
		n, ok := new(big.Int).SetString(text, 10)
		if !ok || n.Sign() < 0 || n.BitLen() > 256 {
			return fmt.Errorf("%.80q is not a number of 256 bits", text)
		}
		b := n.FillBytes(v.Bytes())
		slices.Reverse(b)
		return nil
	}
	digits, ok := strings.CutPrefix(text, "0x")
	if !ok {
		return fmt.Errorf("%.40q does not start with 0x", text)
	}
	b, err := hex.DecodeString(digits)
	if err != nil {
		return err
	}
	if v.Kind() == reflect.Slice {
		v.SetBytes(b)
	} else if copy(v.Bytes(), b); len(b) != v.Len() {
		return fmt.Errorf("%d bytes, want %d", len(b), v.Len())
	}
	return nil
}
