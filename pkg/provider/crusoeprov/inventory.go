package crusoeprov

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strconv"
)

var uuid = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)

// Count accepts JSON integers and protobuf's decimal int64 strings. Fractions,
// overflow, negatives and null are refused instead of rounded or treated as unlimited.
type Count int64

func (c *Count) UnmarshalJSON(raw []byte) error {
	raw = bytes.TrimSpace(raw)
	var value string
	if len(raw) > 0 && raw[0] == '"' {
		if json.Unmarshal(raw, &value) != nil {
			return errors.New("invalid Crusoe count")
		}
	} else {
		value = string(raw)
	}
	if len(value) == 0 || len(value) > 19 {
		return errors.New("invalid Crusoe count")
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return errors.New("invalid Crusoe count")
		}
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return errors.New("Crusoe count overflow")
	}
	*c = Count(n)
	return nil
}

type Project struct {
	ID             string `json:"id"`
	OrganizationID string `json:"organization_id"`
	Name           string `json:"name"`
}

func (c *Client) Projects(ctx context.Context, organization string) ([]Project, error) {
	if !uuid.MatchString(organization) {
		return nil, errors.New("invalid Crusoe organization")
	}
	var response struct {
		Items []Project `json:"items"`
	}
	if err := c.Call(ctx, "GET", "/v1/organizations/projects", url.Values{"org_id": {organization}, "skip_loading_project_resources": {"true"}}, nil, &response); err != nil {
		return nil, err
	}
	if response.Items == nil || len(response.Items) > 64 {
		return nil, errors.New("Crusoe project inventory missing or exceeds bound")
	}
	seen := map[string]bool{}
	for _, p := range response.Items {
		if !uuid.MatchString(p.ID) || p.OrganizationID != organization || seen[p.ID] {
			return nil, errors.New("Crusoe project scope or inventory mismatch")
		}
		seen[p.ID] = true
	}
	return response.Items, nil
}

type Quota struct {
	Type        string `json:"type"`
	Name        string `json:"programmatic_name"`
	Description string `json:"description"`
	Category    string `json:"category"`
	Maximum     *Count `json:"max"`
	Used        *Count `json:"used"`
	Available   *Count `json:"available"`
	Tracking    string `json:"usage_tracking"`
}

// Headroom requires an exact centrally tracked quota. API-reported availability is
// additionally bounded by max-used, so inconsistent or externally tracked facts refuse.
func (q Quota) Headroom() (int64, error) {
	if q.Type == "" || q.Maximum == nil || q.Used == nil || q.Available == nil || q.Tracking != "QUOTA_USAGE_TRACKING_CENTRAL" {
		return 0, errors.New("Crusoe quota evidence incomplete")
	}
	if *q.Maximum < 0 || *q.Used < 0 || *q.Available < 0 {
		return 0, errors.New("Crusoe quota evidence invalid")
	}
	if *q.Used > *q.Maximum {
		return 0, nil
	}
	return min(int64(*q.Available), int64(*q.Maximum-*q.Used)), nil
}
func (c *Client) ProjectQuotas(ctx context.Context, project string) ([]Quota, error) {
	if !uuid.MatchString(project) {
		return nil, errors.New("invalid Crusoe project")
	}
	var response struct {
		Quotas []Quota `json:"quotas"`
	}
	if err := c.Call(ctx, "GET", "/v1/projects/"+project+"/quotas", nil, nil, &response); err != nil {
		return nil, err
	}
	if response.Quotas == nil || len(response.Quotas) > 1024 {
		return nil, errors.New("Crusoe quota inventory missing or exceeds bound")
	}
	seen := map[string]bool{}
	for _, q := range response.Quotas {
		if q.Type == "" || seen[q.Type] {
			return nil, errors.New("Crusoe quota identity missing or repeated")
		}
		seen[q.Type] = true
	}
	return response.Quotas, nil
}

type VM struct {
	ID         string `json:"id"`
	ProjectID  string `json:"project_id"`
	TemplateID string `json:"instance_template_id"`
	Name       string `json:"name"`
	Location   string `json:"location"`
	Type       string `json:"type"`
	State      string `json:"state"`
}

// VMs returns only complete independently scoped inventory. Partial/error results
// are never authoritative absence and must not release allocation reservations.
func (c *Client) VMs(ctx context.Context, project string) ([]VM, error) {
	if !uuid.MatchString(project) {
		return nil, errors.New("invalid Crusoe project")
	}
	out := []VM{}
	ids := map[string]bool{}
	tokens := map[string]bool{}
	next := ""
	for page := 0; page < 128; page++ {
		q := url.Values{"limit": {"100"}, "sort": {"name"}}
		if next != "" {
			q.Set("next_token", next)
		}
		var response struct {
			Items []VM   `json:"items"`
			Next  string `json:"next_page_token"`
		}
		if err := c.Call(ctx, "GET", "/v1/projects/"+project+"/compute/vms/instances", q, nil, &response); err != nil {
			return nil, err
		}
		if response.Items == nil || len(response.Items) > 100 || len(out)+len(response.Items) > 10000 {
			return nil, errors.New("Crusoe VM inventory missing or exceeds bound")
		}
		for _, v := range response.Items {
			if !uuid.MatchString(v.ID) || v.ProjectID != project || ids[v.ID] {
				return nil, errors.New("Crusoe VM inventory scope mismatch or repeated resource")
			}
			ids[v.ID] = true
			out = append(out, v)
		}
		if response.Next == "" {
			return out, nil
		}
		if len(response.Next) > 2048 || tokens[response.Next] {
			return nil, errors.New("Crusoe VM continuation token repeated or exceeds bound")
		}
		tokens[response.Next] = true
		next = response.Next
	}
	return nil, errors.New("Crusoe VM page bound exceeded")
}
