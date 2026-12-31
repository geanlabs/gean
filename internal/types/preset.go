package types

import (
	"bytes"
	"embed"
	"fmt"
	"path"
	"strconv"
	"strings"
	"sync"

	dynssz "github.com/pk910/dynamic-ssz"
)

// presets holds the preset files of the forks Izar builds on, as make presets copies them from the
// pinned consensus-specs commits.
//
//go:embed presets
var presets embed.FS

// Encoder encodes, decodes and hashes containers with the sizes of the preset called name, minimal
// or mainnet.
func Encoder(name string) (*dynssz.DynSsz, error) {
	p, err := lookupPreset(name)
	if err != nil {
		return nil, err
	}
	return p.encoder, nil
}

// preset holds a preset's spec values and the encoder built from them.
type preset struct {
	values  map[string]any
	encoder *dynssz.DynSsz
}

func lookupPreset(name string) (preset, error) {
	all, err := allPresets()
	if err != nil {
		return preset{}, err
	}
	p, ok := all[name]
	if !ok {
		return preset{}, fmt.Errorf("no preset %q", name)
	}
	return p, nil
}

// allPresets reads each preset and builds its encoder, once, as an encoder caches what it learns
// about the types.
var allPresets = sync.OnceValues(func() (map[string]preset, error) {
	all := map[string]preset{}
	for _, name := range []string{"minimal", "mainnet"} {
		values, err := loadPreset(name)
		if err != nil {
			return nil, err
		}
		all[name] = preset{values: values, encoder: dynssz.NewDynSsz(values)}
	}
	return all, nil
})

// loadPreset reads the preset called name, mapping each name it sets, such as SLOTS_PER_EPOCH, to
// its uint64 value: the spec values dynssz.NewDynSsz takes.
func loadPreset(name string) (map[string]any, error) {
	dir := path.Join("presets", name)
	files, err := presets.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("preset %q: %w", name, err)
	}
	preset := map[string]any{}
	for _, file := range files {
		data, err := presets.ReadFile(path.Join(dir, file.Name()))
		if err != nil {
			return nil, err
		}
		if err := parse(preset, data); err != nil {
			return nil, fmt.Errorf("preset %s/%s: %w", name, file.Name(), err)
		}
	}
	return preset, nil
}

// parse adds the "NAME: value" lines of a preset file, refusing a name set twice.
func parse(preset map[string]any, data []byte) error {
	n := 0
	for raw := range bytes.Lines(data) {
		n++
		line := strings.TrimSpace(string(raw))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			return fmt.Errorf("line %d: not NAME: value", n)
		}
		v, err := strconv.ParseUint(strings.TrimSpace(value), 10, 64)
		if err != nil {
			return fmt.Errorf("line %d: %w", n, err)
		}
		if _, dup := preset[name]; dup {
			return fmt.Errorf("line %d: %s is set twice", n, name)
		}
		preset[name] = v
	}
	return nil
}
