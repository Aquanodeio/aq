package api

// CreditsPerDollar converts the server's credit unit to dollars.
const CreditsPerDollar = 100

// TeamCredits is the part of GET /credits the CLI reads.
type TeamCredits struct {
	Credits *float64 `json:"credits"`
	// Line is "comfy" (Aquanode Create) or "general" (Aquanode Run). Empty means the server could
	// not tell, never "Create".
	Line string `json:"line"`
}

// Credits reads the team's balance.
func (c *Client) Credits() (*TeamCredits, error) {
	var out TeamCredits
	if err := c.getJSON("/credits", &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreditPack is one pack on sale.
type CreditPack struct {
	ID       string  `json:"id"`
	PriceUSD float64 `json:"priceUsd"`
	Credits  float64 `json:"credits"`
}

// CreditPacks lists the packs on sale.
func (c *Client) CreditPacks() ([]CreditPack, error) {
	var out struct {
		Packs []CreditPack `json:"packs"`
	}
	if err := c.getJSON("/comfy/pricing", &out); err != nil {
		return nil, err
	}
	return out.Packs, nil
}

// PackCheckout creates a card payment link for a pack. Creating it charges nothing.
func (c *Client) PackCheckout(packID string) (string, error) {
	var out struct {
		URL string `json:"url"`
	}
	if err := c.postJSON("/credits/packs/checkout", map[string]string{"packId": packID, "rail": "whop"}, &out); err != nil {
		return "", err
	}
	return out.URL, nil
}
