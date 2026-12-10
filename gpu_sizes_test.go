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
	models, err := gpuModelsForSize(80)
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
	_, err := gpuModelsForSize(30)
	if err == nil {
		t.Fatal("30GB matches no model in the table and must be refused")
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

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}
