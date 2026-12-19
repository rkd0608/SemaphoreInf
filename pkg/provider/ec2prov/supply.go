package ec2prov

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/semaphoreinf/platform/pkg/provisioning"
)

// ObserveSupply reads account identity, the exact configured AMI, zonal offering, and regional
// vCPU quota minus all consuming on-demand instances in that quota class. Stock is unknown
// until RunInstances. Failure or incomplete pagination never supplies a positive observation.
func (l *Launcher) ObserveSupply(ctx context.Context) (provisioning.Facts, error) {
	f := provisioning.Facts{Account: provisioning.Unknown, Image: provisioning.Unknown, Quota: provisioning.Unknown, Offered: provisioning.Unknown}
	var identity struct {
		Account string `xml:"GetCallerIdentityResult>Account"`
	}
	if err := l.supplyCall(ctx, "sts", "", url.Values{"Action": {"GetCallerIdentity"}, "Version": {"2011-06-15"}}.Encode(), &identity, false); err != nil {
		return f, err
	}
	if identity.Account != l.profile.Account {
		f.Account = provisioning.Denied
		return f, nil
	}
	f.Account = provisioning.Ready
	var images struct {
		Items []struct {
			ID           string `xml:"imageId"`
			Name         string `xml:"name"`
			State        string `xml:"imageState"`
			Owner        string `xml:"imageOwnerId"`
			Public       bool   `xml:"isPublic"`
			Architecture string `xml:"architecture"`
		} `xml:"imagesSet>item"`
	}
	if err := l.call(ctx, url.Values{"Action": {"DescribeImages"}, "Version": {ec2APIVersion}, "ImageId.1": {l.profile.Image}}, &images); err != nil {
		return f, err
	}
	f.Image = provisioning.Denied
	if len(images.Items) == 1 {
		i := images.Items[0]
		if i.ID == l.profile.Image && l.profile.acceptsPublisher(i.Owner, i.Name, i.Public) && i.State == "available" && i.Architecture == "x86_64" {
			f.Image = provisioning.Ready
		}
	}
	var offers struct {
		Items []struct {
			Type     string `xml:"instanceType"`
			Location string `xml:"location"`
		} `xml:"instanceTypeOfferingSet>item"`
	}
	if err := l.call(ctx, url.Values{"Action": {"DescribeInstanceTypeOfferings"}, "Version": {ec2APIVersion}, "LocationType": {"availability-zone"}, "Filter.1.Name": {"instance-type"}, "Filter.1.Value.1": {l.profile.InstanceType}, "Filter.2.Name": {"location"}, "Filter.2.Value.1": {l.profile.AvailabilityZone}}, &offers); err != nil {
		return f, err
	}
	f.Offered = provisioning.Denied
	for _, o := range offers.Items {
		if o.Type == l.profile.InstanceType && o.Location == l.profile.AvailabilityZone {
			f.Offered = provisioning.Ready
		}
	}
	class, code := quotaClass(l.profile.InstanceType)
	if code == "" {
		return f, errors.New("unsupported EC2 quota class")
	}
	var quota struct {
		Quota struct {
			Value       float64
			QuotaCode   string
			ServiceCode string
		}
	}
	if err := l.supplyCall(ctx, "servicequotas", "ServiceQuotasV20190624.GetServiceQuota", `{"ServiceCode":"ec2","QuotaCode":"`+code+`"}`, &quota, true); err != nil {
		return f, err
	}
	if quota.Quota.QuotaCode != code || quota.Quota.ServiceCode != "ec2" || math.IsNaN(quota.Quota.Value) || math.IsInf(quota.Quota.Value, 0) || quota.Quota.Value < 0 || quota.Quota.Value > 1e9 {
		return f, errors.New("invalid EC2 quota response")
	}
	counts := map[string]int64{l.profile.InstanceType: 0}
	seen := map[string]bool{}
	token := ""
	for page := 0; ; page++ {
		if page >= 100 {
			return f, errors.New("EC2 usage pagination bound")
		}
		form := url.Values{"Action": {"DescribeInstances"}, "Version": {ec2APIVersion}, "MaxResults": {"1000"}, "Filter.1.Name": {"instance-state-name"}, "Filter.1.Value.1": {"pending"}, "Filter.1.Value.2": {"running"}, "Filter.1.Value.3": {"stopping"}}
		if token != "" {
			form.Set("NextToken", token)
		}
		var result struct {
			Next         string `xml:"nextToken"`
			Reservations []struct {
				Instances []struct {
					ID        string `xml:"instanceId"`
					Type      string `xml:"instanceType"`
					Lifecycle string `xml:"instanceLifecycle"`
				} `xml:"instancesSet>item"`
			} `xml:"reservationSet>item"`
		}
		if err := l.call(ctx, form, &result); err != nil {
			return f, err
		}
		for _, r := range result.Reservations {
			for _, i := range r.Instances {
				if i.ID == "" || seen["i:"+i.ID] {
					return f, errors.New("invalid EC2 usage inventory")
				}
				seen["i:"+i.ID] = true
				if c, _ := quotaClass(i.Type); c == class && i.Lifecycle == "" {
					counts[i.Type]++
				}
			}
		}
		if result.Next == "" {
			break
		}
		if seen["t:"+result.Next] {
			return f, errors.New("repeated EC2 usage cursor")
		}
		seen["t:"+result.Next] = true
		token = result.Next
	}
	types := make([]string, 0, len(counts))
	for typ := range counts {
		types = append(types, typ)
	}
	sort.Strings(types)
	var used, wanted int64
	for start := 0; start < len(types); start += 100 {
		end := min(start+100, len(types))
		form := url.Values{"Action": {"DescribeInstanceTypes"}, "Version": {ec2APIVersion}}
		for i, typ := range types[start:end] {
			form.Set("InstanceType."+strconv.Itoa(i+1), typ)
		}
		var result struct {
			Items []struct {
				Type string `xml:"instanceType"`
				CPUs int64  `xml:"vCpuInfo>defaultVCpus"`
				GPUs []struct {
					Name  string `xml:"name"`
					Count int64  `xml:"count"`
				} `xml:"gpuInfo>gpus>item"`
			} `xml:"instanceTypeSet>item"`
		}
		if err := l.call(ctx, form, &result); err != nil {
			return f, err
		}
		got := map[string]bool{}
		for _, i := range result.Items {
			n, ok := counts[i.Type]
			if !ok || got[i.Type] || i.CPUs < 1 || i.CPUs > 1e6 {
				return f, errors.New("invalid EC2 type inventory")
			}
			got[i.Type] = true
			used += n * i.CPUs
			if i.Type == l.profile.InstanceType {
				wanted = i.CPUs
				gpuCount := int64(0)
				for _, gpu := range i.GPUs {
					if gpu.Count < 1 || gpu.Count > 1024 || !strings.EqualFold(gpu.Name, l.profile.GPU.Type) {
						return f, errors.New("EC2 accelerator differs from profile")
					}
					gpuCount += gpu.Count
				}
				if gpuCount != int64(l.profile.GPU.Count) {
					return f, errors.New("EC2 accelerator count differs from profile")
				}
			}
		}
		for _, typ := range types[start:end] {
			if !got[typ] {
				return f, errors.New("incomplete EC2 type inventory")
			}
		}
	}
	if wanted < 1 {
		return f, errors.New("missing EC2 type quota units")
	}
	f.Quota = provisioning.Ready
	headroom := int64(quota.Quota.Value) - used
	if headroom > 0 {
		f.AvailableMachines = headroom / wanted
	}
	return f, nil
}

func quotaClass(typ string) (string, string) {
	if strings.HasPrefix(typ, "p") {
		return "p", "L-417A185B"
	}
	if strings.HasPrefix(typ, "g") {
		return "g", "L-DB2E81BA"
	}
	for _, prefix := range []string{"a", "c", "d", "h", "i", "m", "r", "t", "z"} {
		if strings.HasPrefix(typ, prefix) {
			return "standard", "L-1216C47A"
		}
	}
	return "", ""
}

func (l *Launcher) supplyCall(ctx context.Context, service, target, body string, out any, jsonProtocol bool) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+service+"."+l.profile.Region+".amazonaws.com/", strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	if jsonProtocol {
		req.Header.Set("Content-Type", "application/x-amz-json-1.1")
		req.Header.Set("X-Amz-Target", target)
	}
	credentials, err := l.credentials.Retrieve(ctx)
	if err != nil {
		return errors.New("supply credentials unavailable")
	}
	if err := v4.NewSigner().SignHTTP(ctx, credentials, req, digest([]byte(body)), service, l.profile.Region, time.Now()); err != nil {
		return errors.New("supply signing failed")
	}
	resp, err := l.http.Do(req)
	if err != nil {
		return errors.New("supply read failed")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil || len(raw) > 1<<20 || resp.StatusCode != 200 {
		return errors.New("supply response refused")
	}
	if jsonProtocol {
		return json.Unmarshal(raw, out)
	}
	return xml.Unmarshal(raw, out)
}

// Only the stock CPU bootstrap may use the public Amazon Linux 2023 publisher.
// ObserveSupply separately checks the pinned image ID, state and architecture.
func (p LaunchProfile) acceptsPublisher(owner, name string, public bool) bool {
	if p.AgentURL == "" || p.PreparedRuntime {
		return !public && owner == p.Account
	}
	return p.GPU.Count == 0 && public && owner == "137112412989" && strings.HasPrefix(name, "al2023-ami-")
}
