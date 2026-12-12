package crusoeprov

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/provisioning"
)

const project = "11111111-1111-4111-8111-111111111111"
const organization = "22222222-2222-4222-8222-222222222222"

func TestEightGPUVMUsesProviderSliceQuotaAndNeverPretendsImageReady(t *testing.T) {
	target := HostTarget{organization, project, "us-east1-a", "h100-80gb-sxm-ib.8x", "H100-SXM-80GB", 8}
	for _, tc := range []struct {
		name, capacity, quota string
		machines              int64
		quotaState, stock     provisioning.State
		err                   bool
	}{
		{"two_slices_per_vm", `"num_slices":2,"quota_type":"h100","quantity":1`, `"max":"8","used":"0","available":"8"`, 4, provisioning.Ready, provisioning.Ready, false},
		{"zero_quota", `"num_slices":2,"quota_type":"h100","quantity":1`, `"max":"0","used":"0","available":"0"`, 0, provisioning.Ready, provisioning.Ready, false},
		{"partial_slice_not_a_vm", `"num_slices":2,"quota_type":"h100","quantity":1`, `"max":"8","used":"7","available":"1"`, 0, provisioning.Ready, provisioning.Ready, false},
		{"reported_available_cannot_exceed_max_minus_used", `"num_slices":2,"quota_type":"h100","quantity":1`, `"max":"8","used":"4","available":"8"`, 2, provisioning.Ready, provisioning.Ready, false},
		{"zero_stock_distinct_from_quota", `"num_slices":2,"quota_type":"h100","quantity":0`, `"max":"8","used":"0","available":"8"`, 4, provisioning.Ready, provisioning.Denied, false},
		{"missing_slice_mapping", `"quota_type":"h100","quantity":1`, ``, 0, provisioning.Unknown, provisioning.Ready, false},
		{"zero_slice_mapping", `"num_slices":0,"quota_type":"h100","quantity":1`, ``, 0, provisioning.Unknown, provisioning.Ready, false},
		{"missing_quota", `"num_slices":2,"quota_type":"missing","quantity":1`, `"max":"8","used":"0","available":"8"`, 0, provisioning.Unknown, provisioning.Ready, false},
		{"incomplete_quota", `"num_slices":2,"quota_type":"h100","quantity":1`, `"max":"8","used":"0"`, 0, provisioning.Unknown, provisioning.Ready, true},
		{"overflow_quota", `"num_slices":2,"quota_type":"h100","quantity":1`, `"max":"9223372036854775808","used":"0","available":"8"`, 0, provisioning.Unknown, provisioning.Ready, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c, _ := NewClient(fixture, transport(func(req *http.Request) (*http.Response, error) {
				calls++
				if req.Method != "GET" {
					t.Fatal("observer mutated provider state")
				}
				body := ""
				switch req.URL.Path {
				case "/v1/organizations/projects":
					body = fmt.Sprintf(`{"items":[{"id":%q,"organization_id":%q}]}`, project, organization)
				case "/v1/projects/" + project + "/compute/vms/types":
					body = `{"items":[{"product_name":"h100-80gb-sxm-ib.8x","num_gpu":"8","gpu_type":"H100-SXM-80GB","cpu_cores":"176","memory_gb":"960","disk_gb":"1920"}]}`
				case "/v1/capacities":
					if req.URL.Query().Get("product_name") != target.Product || req.URL.Query().Get("location") != target.Location {
						t.Fatal("missing capacity scope")
					}
					body = `{"items":[{"type":"h100-80gb-sxm-ib.8x","location":"us-east1-a",` + tc.capacity + `}]}`
				case "/v1/projects/" + project + "/quotas":
					body = `{"quotas":[{"type":"h100","usage_tracking":"QUOTA_USAGE_TRACKING_CENTRAL",` + tc.quota + `}]}`
				default:
					t.Fatal(req.URL.Path)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			}))
			o, err := NewSupplyObserver(c, target)
			if err != nil {
				t.Fatal(err)
			}
			r, err := o.InspectSupply(t.Context())
			if (err != nil) != tc.err {
				t.Fatal(r, err)
			}
			if err != nil {
				return
			}
			if r.Facts.AvailableMachines != tc.machines || r.Facts.Quota != tc.quotaState || r.Facts.Capacity != tc.stock || r.Facts.Image != provisioning.Unknown {
				t.Fatalf("%+v", r)
			}
			now := time.Now()
			scope := provisioning.Scope{Provider: "crusoe", Profile: "fixture", Placement: "zone", Epoch: 1}
			s := provisioning.Snapshot{Version: provisioning.Version, Scope: scope, ObservedAt: now, ExpiresAt: now.Add(time.Minute), Facts: r.Facts}
			if s.Reason(scope, now) != "image_unknown" {
				t.Fatalf("unverified image authorized: %+v", s)
			}
			if calls > 4 {
				t.Fatal("unbounded observer calls")
			}
		})
	}
}

func TestCapacityRefusesMissingRepeatedWrongScopeAndOverflow(t *testing.T) {
	for _, body := range []string{
		`{}`,
		`{"items":[{"type":"other.8x","location":"us-east1-a","quantity":1}]}`,
		`{"items":[{"type":"h100.8x","location":"other","quantity":1}]}`,
		`{"items":[{"type":"h100.8x","location":"us-east1-a"}]}`,
		`{"items":[{"type":"h100.8x","location":"us-east1-a","quantity":4294967296}]}`,
		`{"items":[{"type":"h100.8x","location":"us-east1-a","quantity":1,"num_slices":4294967296}]}`,
		`{"items":[{"type":"h100.8x","location":"us-east1-a","quantity":1},{"type":"h100.8x","location":"us-east1-a","quantity":2}]}`,
	} {
		c, _ := NewClient(fixture, transport(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		}))
		if r, err := c.Capacities(t.Context(), "h100.8x", "us-east1-a"); err == nil || r != nil {
			t.Fatal("unsafe capacity accepted", body)
		}
	}
}

func TestRecordedCapacityRepeatsAreNotAddedOrTreatedAsExtraStock(t *testing.T) {
	raw, err := os.ReadFile("testdata/h100-capacities-20261212.json")
	if err != nil {
		t.Fatal(err)
	}
	c, _ := NewClient(fixture, transport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
	}))
	rows, err := c.Capacities(t.Context(), "h100-80gb-sxm-ib.8x", "")
	if err != nil || len(rows) != 3 {
		t.Fatal(rows, err)
	}
	for _, row := range rows {
		if row.Quantity == nil || *row.Quantity != 0 || row.Slices == nil || *row.Slices != 2 {
			t.Fatal(row)
		}
	}
}

func TestTargetScopeAndWholeHostShapeCannotBeChangedToFitAnApp(t *testing.T) {
	for _, wrong := range []string{"project", "shape", "missing_shape"} {
		calls := 0
		c, _ := NewClient(fixture, transport(func(req *http.Request) (*http.Response, error) {
			calls++
			body := fmt.Sprintf(`{"items":[{"id":%q,"organization_id":%q}]}`, project, organization)
			if wrong == "project" {
				body = `{"items":[]}`
			}
			if strings.HasSuffix(req.URL.Path, "/types") {
				body = `{"items":[{"product_name":"h100.8x","num_gpu":8,"gpu_type":"H100","cpu_cores":176,"memory_gb":960,"disk_gb":1920}]}`
				if wrong == "missing_shape" {
					body = `{"items":[{"product_name":"h100.8x","gpu_type":"H100"}]}`
				}
			}
			if calls > 2 {
				t.Fatal("queried capacity after scope/shape failure")
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		}))
		o, _ := NewSupplyObserver(c, HostTarget{organization, project, "us-east1-a", "h100.8x", "H100", 1})
		r, err := o.InspectSupply(t.Context())
		if wrong == "missing_shape" {
			if err == nil {
				t.Fatal("missing shape accepted")
			}
			continue
		}
		if err != nil || r.Facts.AvailableMachines != 0 || (r.Facts.Account != provisioning.Denied && r.Facts.Offered != provisioning.Denied) {
			t.Fatal(r, err)
		}
	}
}
