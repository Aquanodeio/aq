package main

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/Aquanodeio/aq/internal/api"
)

// --gpu size presets for `aq run` (Run spec 3.3): a VRAM size like "24GB"
// expands to the gpuModels list of every model carrying exactly that much
// VRAM, from the table below; anything else passes through as an exact model
// name. Placement then ranks cheapest across the listed models. This is the
// CLI-side mirror of the console's GPU size presets.

// gpuVRAMTable maps exact marketplace GPU model names (the same names
// `aq gpus` prints, and hardware.gpuModels expects, from the orchestrator's
// gpu-names.ts canonical list, 2026-12-11) to per-GPU VRAM in GB. Match is
// EXACT, never a substring.
//
// Coverage-gap guard: the table is only as complete as that list was the day
// it was copied. A size query cross-checks the table against the live
// hardware-availability universe (the same guard design 3.3 puts on the
// console's presets) and refuses by name when the feed carries a model the
// table lacks, instead of silently sizing from a stale table.
var gpuVRAMTable = map[string]int{
	"B300":       288,
	"MI300X":     192,
	"B200":       180,
	"H200":       141,
	"H100":       80,
	"A800":       80,
	"A100":       80,
	"DGXA100":    80,
	"A40":        48,
	"A6000":      48,
	"6000ADA":    48,
	"L40S":       48,
	"L40":        48,
	"5000ADA":    32,
	"RTX5090":    32,
	"P40":        24,
	"A5000":      24,
	"RTX4090":    24,
	"RTX3090":    24,
	"A10":        24,
	"T4":         16,
	"V100":       16,
	"RTX5070TI":  16,
	"RTX5080":    16,
	"RTX5060TI":  16,
	"RTX4070TIS": 16,
	"RTX4080S":   16,
	"RTX4080":    16,
	"RTX5070":    12,
	"RTX3080":    10,
	"A4000":      16,
}

// gpuSizeSyntax matches a VRAM size argument: a number followed by "GB",
// case-insensitively ("24GB", "24 gb", "80GB"). Anything that does not match
// is treated as an exact model name and passed through untouched.
var gpuSizeSyntax = regexp.MustCompile(`(?i)^\s*(\d+)\s*gb\s*$`)

// parseGPUSize returns the GB when arg is size-shaped ("24GB"), and ok=false
// when it is not (a model name to pass through exactly).
func parseGPUSize(arg string) (int, bool) {
	m := gpuSizeSyntax.FindStringSubmatch(arg)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// gpuModelsForSize expands a VRAM size into the exact model names carrying
// that much VRAM, naming the accepted sizes on refusal.
func gpuModelsForSize(sizeGB int) ([]string, error) {
	var models []string
	for name, vram := range gpuVRAMTable {
		if vram == sizeGB {
			models = append(models, name)
		}
	}
	if len(models) == 0 {
		return nil, fmt.Errorf("unknown GPU size %dGB: accepted sizes are %s. Or pass an exact model name as shown by `aq gpus` (e.g. --gpu RTX4090)",
			sizeGB, strings.Join(acceptedGPUSizes(), ", "))
	}
	sort.Strings(models)
	return models, nil
}

// acceptedGPUSizes lists the distinct VRAM sizes the table carries, ascending.
func acceptedGPUSizes() []string {
	seen := map[int]bool{}
	var sizes []string
	for _, vram := range gpuVRAMTable {
		if !seen[vram] {
			seen[vram] = true
			sizes = append(sizes, fmt.Sprintf("%dGB", vram))
		}
	}
	sort.Slice(sizes, func(i, j int) bool {
		a, _ := parseGPUSize(sizes[i])
		b, _ := parseGPUSize(sizes[j])
		return a < b
	})
	return sizes
}

// checkGPUModelUniverse is the coverage-gap guard: every model the live feed
// carries must exist in gpuVRAMTable, else a size query would silently size
// from a stale table. Missing names are refused with the fix named. The
// universe comes from GET /jobs/hardware-availability (team-scoped), the same
// source the console presets are checked against.
func checkGPUModelUniverse(models []api.HardwareAvailabilityModel) error {
	var missing []string
	for _, m := range models {
		if _, ok := gpuVRAMTable[m.GPUModel]; !ok {
			missing = append(missing, m.GPUModel)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf("the marketplace carries GPU model(s) this aq build's size table lacks: %s. Pass an exact --gpu <model> instead of a size until aq is updated",
			strings.Join(missing, ", "))
	}
	return nil
}
