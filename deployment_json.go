package main

import "github.com/Aquanodeio/aq/internal/api"

// deploymentJSON is one deployment in `aq ls --json` and `aq status --json`.
//
// It is a list of chosen fields, never the server's row as sent: that row
// carries the service password, and JSON output ends up in logs.
type deploymentJSON struct {
	ID        int    `json:"id"`
	Name      string `json:"name"`
	Status    string `json:"status"`
	Provider  string `json:"provider"`
	GPU       string `json:"gpu"`
	GPUCount  int    `json:"gpu_count"`
	CreatedAt string `json:"created_at,omitempty"`
	// Spot, PricePerHour, FailCode and FailReason are absent when the server
	// did not say. Absent is unknown, never false, free or fine.
	Spot         *bool    `json:"spot,omitempty"`
	PricePerHour *float64 `json:"price_per_hour,omitempty"`
	Currency     string   `json:"currency,omitempty"`
	FailCode     string   `json:"fail_code,omitempty"`
	FailReason   string   `json:"fail_reason,omitempty"`
}

func toDeploymentJSON(d api.Deployment) deploymentJSON {
	out := deploymentJSON{
		ID: d.ID, Name: d.Name, Status: d.Status, Provider: d.Provider,
		GPU: d.GPU, GPUCount: d.GPUCount, CreatedAt: d.CreatedAt,
		Spot: d.Spot, FailCode: d.FailCode, FailReason: d.FailReason,
	}
	switch {
	case d.ProviderListPricePerHour > 0:
		price := float64(d.ProviderListPricePerHour)
		out.PricePerHour, out.Currency = &price, "USD"
	case d.PricePerSecond > 0:
		price := float64(d.PricePerSecond) * 3600
		out.PricePerHour, out.Currency = &price, d.Currency
	}
	return out
}
