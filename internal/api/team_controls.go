package api

import "net/url"

// Team controls an agent or script needs without the web: spend limits
// (`aq limits`), hosted provider keys (`aq keys`) and the cost view
// (`aq costs`). Each is a thin call over the route the console already uses.

// SpendLimit is one row of GET /teams/spend-limits. A cap is a pointer because
// "no cap set" is a real state, not zero.
type SpendLimit struct {
	ID              string  `json:"id"`
	SubjectType     string  `json:"subjectType"` // "member" | "apiKey"
	SubjectID       string  `json:"subjectId"`
	SubjectLabel    *string `json:"subjectLabel"`
	MonthlyCapCents *int64  `json:"monthlyCapCents"`
	PerRunCapCents  *int64  `json:"perRunCapCents"`
}

// SpendLimits lists the team's spend limits.
func (c *Client) SpendLimits() ([]SpendLimit, error) {
	var out struct {
		Limits []SpendLimit `json:"limits"`
	}
	if err := c.getJSON("/teams/spend-limits", &out); err != nil {
		return nil, err
	}
	return out.Limits, nil
}

// SetSpendLimitRequest is the PUT /teams/spend-limits body. A cap is sent only
// when its Set flag is true: an absent key leaves that cap unchanged on the
// server, and an explicit JSON null removes it, so the three states need a
// map rather than two nullable fields.
type SetSpendLimitRequest struct {
	SubjectType string
	SubjectID   string
	// Monthly/PerRun: nil pointer with Set* true sends null (remove the cap).
	SetMonthly, SetPerRun bool
	MonthlyCapCents       *int64
	PerRunCapCents        *int64
}

// SetSpendLimit upserts one subject's caps.
func (c *Client) SetSpendLimit(req SetSpendLimitRequest) (*SpendLimit, error) {
	body := map[string]any{"subjectType": req.SubjectType, "subjectId": req.SubjectID}
	if req.SetMonthly {
		body["monthlyCapCents"] = req.MonthlyCapCents // nil marshals to null
	}
	if req.SetPerRun {
		body["perRunCapCents"] = req.PerRunCapCents
	}
	var out SpendLimit
	if err := c.putJSON("/teams/spend-limits", body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// HostedKey is one entry of GET /connector/hosted-keys: status only, the
// server never returns a key value.
type HostedKey struct {
	Provider    string `json:"provider"`
	Fingerprint string `json:"fingerprint"`
	CreatedAt   string `json:"createdAt"`
	Status      string `json:"status"`
	Detail      string `json:"detail,omitempty"`
}

// HostedKeys lists the team's browser/API-added provider keys.
func (c *Client) HostedKeys() ([]HostedKey, error) {
	var out struct {
		Keys []HostedKey `json:"keys"`
	}
	if err := c.getJSON("/connector/hosted-keys", &out); err != nil {
		return nil, err
	}
	return out.Keys, nil
}

// AddHostedKey stores (or rotates) a provider key: POST /connector/hosted-keys
// with { provider, fields }. The fields are credentials: they ride the request
// body only, and the returned summary has no value in it.
func (c *Client) AddHostedKey(provider string, fields map[string]string) (*HostedKey, error) {
	var out HostedKey
	body := map[string]any{"provider": provider, "fields": fields}
	if err := c.postJSON("/connector/hosted-keys", body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RevokeHostedKey deletes the team's stored key for one provider.
func (c *Client) RevokeHostedKey(provider string) error {
	return c.deleteJSON("/connector/hosted-keys/"+url.PathEscape(provider), nil)
}

// CostSlice is one row of a cost breakdown. Key and Label are pointers: null
// is "unattributed / could not look", never a guessed name.
type CostSlice struct {
	Key        *string `json:"key"`
	Label      *string `json:"label"`
	GPUSeconds float64 `json:"gpuSeconds"`
	CostCents  float64 `json:"costCents"`
}

// Costs is GET /usage/costs: estimated list-price spend, not a bill.
type Costs struct {
	Period struct {
		From string `json:"from"`
		To   string `json:"to"`
	} `json:"period"`
	Totals struct {
		GPUSeconds float64 `json:"gpuSeconds"`
		CostCents  float64 `json:"costCents"`
	} `json:"totals"`
	ByProvider []CostSlice `json:"byProvider"`
	ByMember   []CostSlice `json:"byMember"`
	ByAPIKey   []CostSlice `json:"byApiKey"`
}

// Costs reads the cost view for a period; empty from/to use the server default
// (the current UTC calendar month).
func (c *Client) Costs(from, to string) (*Costs, error) {
	q := url.Values{}
	if from != "" {
		q.Set("from", from)
	}
	if to != "" {
		q.Set("to", to)
	}
	path := "/usage/costs"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var out Costs
	if err := c.getJSON(path, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
