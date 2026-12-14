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
	// PRO6000 variants are 96 GB cards. A feed row may report a smaller
	// memory (a split card); the feed value wins per row (see modelVRAM).
	"PRO6000":   96,
	"PRO6000WS": 96,
	"PRO6000SE": 96,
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

// gpuMemoryDigits reads the number out of a feed memory string ("96 GB").
var gpuMemoryDigits = regexp.MustCompile(`(\d+(?:\.\d+)?)`)

// modelVRAM sizes one feed model: the FEED's own memory field first (what the
// console does), the table only as the fallback. ok=false means neither knows.
func modelVRAM(m api.HardwareAvailabilityModel) (int, bool) {
	if m.GPUMemory != nil {
		if d := gpuMemoryDigits.FindString(*m.GPUMemory); d != "" {
			if f, err := strconv.ParseFloat(d, 64); err == nil && f > 0 {
				return int(f + 0.5), true
			}
		}
	}
	v, ok := gpuVRAMTable[m.GPUModel]
	return v, ok
}

// gpuModelsForSize expands a VRAM size into the exact feed model names
// carrying that much VRAM, naming the accepted sizes on refusal. A model that
// neither the feed nor the table can size is checkGPUModelUniverse's refusal,
// run first by the caller.
func gpuModelsForSize(sizeGB int, feed []api.HardwareAvailabilityModel) ([]string, error) {
	var models []string
	sizes := map[int]bool{}
	for _, m := range feed {
		vram, ok := modelVRAM(m)
		if !ok {
			continue
		}
		sizes[vram] = true
		if vram == sizeGB {
			models = append(models, m.GPUModel)
		}
	}
	if len(models) == 0 {
		return nil, fmt.Errorf("no GPU model on the market has %dGB: accepted sizes are %s. Or pass an exact model name as shown by `aq gpus` (e.g. --gpu RTX4090)",
			sizeGB, strings.Join(sortedSizes(sizes), ", "))
	}
	sort.Strings(models)
	return models, nil
}

func sortedSizes(set map[int]bool) []string {
	var n []int
	for v := range set {
		n = append(n, v)
	}
	sort.Ints(n)
	out := make([]string, 0, len(n))
	for _, v := range n {
		out = append(out, fmt.Sprintf("%dGB", v))
	}
	return out
}

// checkGPUModelUniverse is the coverage-gap guard: every model the live feed
// carries must be sizable, from its own memory field or else the table, or a
// size query would silently drop it. Only a model absent from BOTH is refused,
// by name. The
// universe comes from GET /jobs/hardware-availability (team-scoped), the same
// source the console presets are checked against.
func checkGPUModelUniverse(models []api.HardwareAvailabilityModel) error {
	var missing []string
	for _, m := range models {
		if _, ok := modelVRAM(m); !ok {
			missing = append(missing, m.GPUModel)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf("the marketplace carries GPU model(s) neither the feed nor this aq build's size table can size: %s. Pass an exact --gpu <model> instead of a size until aq is updated",
			strings.Join(missing, ", "))
	}
	return nil
}
