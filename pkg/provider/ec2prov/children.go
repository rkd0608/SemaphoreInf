package ec2prov

import (
	"context"
	"errors"
	"net/url"
	"regexp"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// Owned children of a worker instance. The launcher tags the root volume and the network
// interface at launch; it never allocates an address, but a tagged one is still inventoried.
const (
	childVolume    = "volume"
	childInterface = "network-interface"
	childAddress   = "address"
)

var childRef = map[string]*regexp.Regexp{
	childVolume:    regexp.MustCompile(`^vol-[0-9a-f]{8,17}$`),
	childInterface: regexp.MustCompile(`^eni-[0-9a-f]{8,17}$`),
	childAddress:   regexp.MustCompile(`^eipalloc-[0-9a-f]{8,17}$`),
}

// ExpectedChildren are the child kinds every launch makes.
func (l *Launcher) ExpectedChildren() []string { return []string{childInterface, childVolume} }

// InspectChildren lists every volume, network interface and address carrying the allocation's
// and cluster's tags, across all pages. A volume is gone once deleted; an interface or address
// is gone once it is no longer listed.
func (l *Launcher) InspectChildren(ctx context.Context, cluster, allocation string) ([]appdir.ChildResource, error) {
	if !safeID.MatchString(cluster) || !safeID.MatchString(allocation) {
		return nil, errors.New("invalid cluster or allocation")
	}
	tagged := func(action string) url.Values {
		return url.Values{
			"Action": {action}, "Version": {ec2APIVersion},
			"Filter.1.Name": {"tag:" + clusterTagKey}, "Filter.1.Value.1": {cluster},
			"Filter.2.Name": {"tag:" + allocationTagKey}, "Filter.2.Value.1": {allocation},
		}
	}
	var out []appdir.ChildResource
	volumes, err := l.childPages(ctx, tagged("DescribeVolumes"), func(raw *childResponse) []appdir.ChildResource {
		var items []appdir.ChildResource
		for _, v := range raw.Volumes {
			items = append(items, appdir.ChildResource{
				Kind: childVolume, Ref: v.ID, State: v.Status, Gone: v.Status == "deleted", Deletable: v.Status == "available",
			})
		}
		return items
	})
	if err != nil {
		return nil, err
	}
	interfaces, err := l.childPages(ctx, tagged("DescribeNetworkInterfaces"), func(raw *childResponse) []appdir.ChildResource {
		var items []appdir.ChildResource
		for _, n := range raw.Interfaces {
			items = append(items, appdir.ChildResource{Kind: childInterface, Ref: n.ID, State: n.Status, Deletable: n.Status == "available"})
		}
		return items
	})
	if err != nil {
		return nil, err
	}
	var addresses childResponse
	if err := l.call(ctx, tagged("DescribeAddresses"), &addresses); err != nil {
		return nil, err
	}
	out = append(append(out, volumes...), interfaces...)
	for _, a := range addresses.Addresses {
		state := "associated"
		if a.Association == "" {
			state = "unassociated"
		}
		out = append(out, appdir.ChildResource{Kind: childAddress, Ref: a.ID, State: state, Deletable: a.Association == ""})
	}
	for _, c := range out {
		if !childRef[c.Kind].MatchString(c.Ref) {
			return nil, errors.New("EC2 inventory returned an invalid child resource")
		}
	}
	return out, nil
}

// DeleteChild deletes one detached child. A child that no longer exists is already deleted.
func (l *Launcher) DeleteChild(ctx context.Context, child appdir.ChildResource) error {
	pattern, known := childRef[child.Kind]
	if !known || !pattern.MatchString(child.Ref) {
		return errors.New("invalid child resource")
	}
	form := url.Values{"Version": {ec2APIVersion}}
	notFound := ""
	switch child.Kind {
	case childVolume:
		form.Set("Action", "DeleteVolume")
		form.Set("VolumeId", child.Ref)
		notFound = "InvalidVolume.NotFound"
	case childInterface:
		form.Set("Action", "DeleteNetworkInterface")
		form.Set("NetworkInterfaceId", child.Ref)
		notFound = "InvalidNetworkInterfaceID.NotFound"
	case childAddress:
		form.Set("Action", "ReleaseAddress")
		form.Set("AllocationId", child.Ref)
		notFound = "InvalidAllocationID.NotFound"
	}
	err := l.call(ctx, form, nil)
	var apiErr *ec2Error
	if errors.As(err, &apiErr) && apiErr.Code == notFound {
		return nil
	}
	return err
}

type childResponse struct {
	NextToken string `xml:"nextToken"`
	Volumes   []struct {
		ID     string `xml:"volumeId"`
		Status string `xml:"status"`
	} `xml:"volumeSet>item"`
	Interfaces []struct {
		ID     string `xml:"networkInterfaceId"`
		Status string `xml:"status"`
	} `xml:"networkInterfaceSet>item"`
	Addresses []struct {
		ID          string `xml:"allocationId"`
		Association string `xml:"associationId"`
	} `xml:"addressesSet>item"`
}

// childPages follows NextToken for a paged child listing.
func (l *Launcher) childPages(ctx context.Context, form url.Values, items func(*childResponse) []appdir.ChildResource) ([]appdir.ChildResource, error) {
	form.Set("MaxResults", listPageSize)
	var out []appdir.ChildResource
	seen := map[string]bool{}
	for range maxListPages {
		var page childResponse
		if err := l.call(ctx, form, &page); err != nil {
			return nil, err
		}
		out = append(out, items(&page)...)
		if page.NextToken == "" {
			return out, nil
		}
		if seen[page.NextToken] {
			return nil, errors.New("EC2 child listing repeated a page token")
		}
		seen[page.NextToken] = true
		form.Set("NextToken", page.NextToken)
	}
	return nil, errors.New("EC2 child listing did not finish")
}
