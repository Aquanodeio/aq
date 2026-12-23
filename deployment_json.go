package main

import (
	"math"
	"strings"

	"github.com/Aquanodeio/aq/internal/api"
)

// deploymentJSON is one deployment in `aq ls --json` and `aq status --json`.
//
// It is a list of chosen fields, never the server's row as sent: that row
// carries the service password, and JSON output ends up in logs.
//
// A key the server did not send is absent, never "" or 0: absent is unknown.
type deploymentJSON struct {
	ID         int    `json:"id"`
	Name       string `json:"name,omitempty"`
	Status     string `json:"status,omitempty"`
	FailCode   string `json:"fail_code,omitempty"`
	FailReason string `json:"fail_reason,omitempty"`
	CreatedAt  string `json:"created_at,omitempty"`
	ClosedAt   string `json:"closed_at,omitempty"`
	Provider   string `json:"provider,omitempty"`
	// Region is the provider's own code. The row's display name ("Ohio, US") is
	// not a code and is never put here.
	Region       string   `json:"region,omitempty"`
	Spot         *bool    `json:"spot,omitempty"`
	GPU          string   `json:"gpu,omitempty"`
	GPUCount     int      `json:"gpu_count,omitempty"`
	PricePerHour *float64 `json:"price_per_hour,omitempty"`
	Currency     string   `json:"currency,omitempty"`
	SSHUser      string   `json:"ssh_user,omitempty"`
	SSHHost      string   `json:"ssh_host,omitempty"`
	SSHPort      string   `json:"ssh_port,omitempty"`
}

func toDeploymentJSON(d api.Deployment) deploymentJSON {
	out := deploymentJSON{
		ID: d.ID, Name: d.Name, Status: d.Status, FailCode: d.FailCode, FailReason: d.FailReason,
		CreatedAt: d.CreatedAt, ClosedAt: d.ClosedAt, Provider: d.Provider,
		Region: strings.TrimSpace(d.RegionCode), Spot: d.Spot,
		GPU: d.GPU, GPUCount: d.GPUCount, SSHUser: d.SSHLoginUser,
	}
	// Only the port-22 entry: app_url can be another service on another host.
	if u, ok := d.SSHServiceURL(); ok {
		if host, port, ok := sshEndpoint(u); ok {
			out.SSHHost, out.SSHPort = host, port
		}
	}
	switch {
	case d.ProviderListPricePerHour > 0:
		price := float64(d.ProviderListPricePerHour)
		out.PricePerHour, out.Currency = &price, "USD"
	case d.PricePerSecond > 0:
		// A per-second rate times 3600 carries float noise past any real price.
		price := math.Round(float64(d.PricePerSecond)*3600*1e6) / 1e6
		out.PricePerHour, out.Currency = &price, d.Currency
	}
	return out
}
