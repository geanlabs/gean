package types

import (
	"bytes"
	"embed"
	"fmt"
	"path"
	"strconv"
	"strings"
)

// presets holds the preset files of the forks PQ builds on, as make presets copies them from the
// pinned consensus-specs commit.
//
//go:embed presets
var presets embed.FS

// LoadPreset reads the preset called name, minimal or mainnet, mapping each name it sets, such as
// SLOTS_PER_EPOCH, to its uint64 value: the spec values dynssz.NewDynSsz takes.
func LoadPreset(name string) (map[string]any, error) {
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
