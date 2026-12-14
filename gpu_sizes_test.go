package main

import (
	"strings"
	"testing"

	"github.com/Aquanodeio/aq/internal/api"
)

func TestParseGPUSizeAcceptsSizeShapesAndRejectsModelNames(t *testing.T) {
	for arg, want := range map[string]struct {
		size   int
		isSize bool
	}{
		"24GB":    {24, true},
		"80 gb":   {80, true},
		"48Gb":    {48, true},
		" 16GB ":  {16, true},
		"RTX4090": {0, false},
		"H100":    {0, false},
		"24":      {0, false},
		"0GB":     {0, false},
		"GB":      {0, false},
	} {
		size, isSize := parseGPUSize(arg)
		if isSize != want.isSize || size != want.size {
			t.Errorf("parseGPUSize(%q) = (%d, %v), want (%d, %v)", arg, size, isSize, want.size, want.isSize)
		}
	}
}

func TestGPUModelsForSizeExpandsExactVRAMMatches(t *testing.T) {
	models, err := gpuModelsForSize(80, feedOf("H100", "A100", "RTX4090"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !contains(models, "H100") || !contains(models, "A100") {
		t.Errorf("80GB should expand to the 80GB models, got %v", models)
	}
	if contains(models, "RTX4090") {
		t.Errorf("24GB models must never satisfy an 80GB ask, got %v", models)
	}
}

func TestGPUModelsForSizeRefusesAnUnknownSizeByName(t *testing.T) {
	_, err := gpuModelsForSize(30, feedOf("H100", "RTX4090"))
	if err == nil {
		t.Fatal("30GB matches no model and must be refused")
	}
	msg := err.Error()
	if !strings.Contains(msg, "30GB") || !strings.Contains(msg, "24GB") {
		t.Errorf("refusal must name the asked size and list accepted ones, got: %s", msg)
	}
}

func TestCheckGPUModelUniverseRefusesAModelTheTableLacks(t *testing.T) {
	err := checkGPUModelUniverse(nil)
	if err != nil {
		t.Fatalf("an empty universe has nothing missing: %v", err)
	}
	if err := checkGPUModelUniverse([]api.HardwareAvailabilityModel{{GPUModel: "H100"}}); err != nil {
		t.Fatalf("a known model must pass: %v", err)
	}
	err = checkGPUModelUniverse([]api.HardwareAvailabilityModel{{GPUModel: "H100"}, {GPUModel: "TOTALLY-NEW-CARD"}})
	if err == nil || !strings.Contains(err.Error(), "TOTALLY-NEW-CARD") {
		t.Errorf("a feed model the table lacks must be refused by name, got: %v", err)
	}
}

func feedOf(names ...string) []api.HardwareAvailabilityModel {
	var out []api.HardwareAvailabilityModel
	for _, n := range names {
		out = append(out, api.HardwareAvailabilityModel{GPUModel: n})
	}
	return out
}

func memModel(name, mem string) api.HardwareAvailabilityModel {
	return api.HardwareAvailabilityModel{GPUModel: name, GPUMemory: &mem}
}

// The live prod feed carries PRO6000 variants; a size query must not be blocked.
func TestSizeQueryWithPRO6000InTheFeedIsNotBlocked(t *testing.T) {
	feed := []api.HardwareAvailabilityModel{
		memModel("PRO6000", "96 GB"), memModel("PRO6000SE", "96 GB"), memModel("PRO6000WS", "96GB"),
		memModel("RTX4090", "24 GB"),
	}
	if err := checkGPUModelUniverse(feed); err != nil {
		t.Fatalf("PRO6000 with a memory field must pass the guard: %v", err)
	}
	models, err := gpuModelsForSize(24, feed)
	if err != nil || len(models) != 1 || models[0] != "RTX4090" {
		t.Fatalf("24GB = %v, %v", models, err)
	}
	models, _ = gpuModelsForSize(96, feed)
	if len(models) != 3 {
		t.Fatalf("96GB should be the three PRO6000 variants, got %v", models)
	}
}

// A split card reports its own smaller memory: the feed wins over the table.
func TestFeedMemoryWinsOverTheTablePerRow(t *testing.T) {
	feed := []api.HardwareAvailabilityModel{memModel("PRO6000", "24 GB")}
	models, err := gpuModelsForSize(24, feed)
	if err != nil || len(models) != 1 {
		t.Fatalf("split card must size from the feed, got %v, %v", models, err)
	}
	if m, _ := gpuModelsForSize(96, feed); len(m) != 0 {
		t.Fatalf("a 24GB row must not satisfy 96GB, got %v", m)
	}
}

// A model with no memory anywhere still refuses by name.
func TestModelWithNoMemoryAnywhereStillRefusesByName(t *testing.T) {
	feed := []api.HardwareAvailabilityModel{memModel("H100", "80 GB"), {GPUModel: "MYSTERY-9"}, memModel("UNLISTED", "garbage")}
	err := checkGPUModelUniverse(feed)
	if err == nil || !strings.Contains(err.Error(), "MYSTERY-9") || !strings.Contains(err.Error(), "UNLISTED") {
		t.Fatalf("err = %v", err)
	}
	if err := checkGPUModelUniverse([]api.HardwareAvailabilityModel{memModel("NEWCARD", "32 GB")}); err != nil {
		t.Fatalf("a new model whose feed row reports memory is sizable: %v", err)
	}
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}
