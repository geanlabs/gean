// Package version names the program that runs.
package version

import "runtime/debug"

// String names gean and the commit that it was built from, if that is known.
func String() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" {
				return "gean/" + setting.Value[:min(8, len(setting.Value))]
			}
		}
	}
	return "gean"
}
