package ec2prov

import (
	"errors"
	"net/http"
	"net/url"
	"testing"

	"github.com/semaphoreinf/platform/pkg/provider/internal/conformance"
)

func TestPreparedEC2MachineConformance(t *testing.T) {
	for _, lost := range []bool{false, true} {
		name := "create receipt"
		if lost {
			name = "accepted create with lost reply"
		}
		t.Run(name, func(t *testing.T) {
			const instance = "i-0123456789abcdef0"
			const volume = "vol-0123456789abcdef0"
			req := preparedRequest(t)
			var creates int
			var instanceState string
			hasVolume := false
			l, _ := newStubLauncher(t, func(form url.Values) (int, string, error) {
				switch form.Get("Action") {
				case "RunInstances":
					creates++
					if form.Get("ClientToken") != req.AllocationID ||
						form.Get("TagSpecification.1.Tag.1.Value") != req.AllocationID ||
						form.Get("TagSpecification.1.Tag.2.Value") != req.Cluster {
						t.Fatal("create did not bind the allocation token and tags")
					}
					instanceState, hasVolume = "running", true
					if lost {
						return 0, "", errors.New("reply lost after commit")
					}
					return http.StatusOK, "<RunInstancesResponse><instancesSet><item><instanceId>" +
						instance + "</instanceId></item></instancesSet></RunInstancesResponse>", nil
				case "DescribeInstances":
					if id := form.Get("InstanceId.1"); id != "" {
						if id != instance {
							t.Fatal("inspection requested a different instance")
						}
					} else {
						if form.Get("Filter.1.Value.1") != req.Cluster {
							t.Fatal("list is missing its cluster scope")
						}
						if scope := form.Get("Filter.2.Value.1"); scope != "" && scope != req.AllocationID {
							t.Fatal("inspection requested a different allocation")
						}
						if instanceState != "" && form.Get("NextToken") == "" {
							// The first page is empty. The adapter must continue to the second page.
							return http.StatusOK, describeXML("worker-page"), nil
						}
					}
					if instanceState == "" {
						return http.StatusOK, describeXML(""), nil
					}
					return http.StatusOK, describeXML("", instanceXML(instance, instanceState, req.AllocationID, "ami-0abc", "subnet-private")), nil
				case "TerminateInstances":
					if form.Get("InstanceId.1") != instance {
						t.Fatal("termination targeted a different instance")
					}
					instanceState = "terminated"
					return http.StatusOK, "<TerminateInstancesResponse/>", nil
				case "DescribeVolumes", "DescribeNetworkInterfaces", "DescribeAddresses":
					if form.Get("Filter.1.Value.1") != req.Cluster || form.Get("Filter.2.Value.1") != req.AllocationID {
						t.Fatal("child inventory is missing its exact ownership scope")
					}
					if form.Get("Action") == "DescribeVolumes" && hasVolume {
						return http.StatusOK, "<DescribeVolumesResponse><volumeSet><item><volumeId>" +
							volume + "</volumeId><status>available</status></item></volumeSet></DescribeVolumesResponse>", nil
					}
					return http.StatusOK, "<EmptyResponse/>", nil
				case "DeleteVolume":
					if instanceState != "terminated" || form.Get("VolumeId") != volume {
						t.Fatal("cleanup targeted the wrong volume or ran before termination")
					}
					hasVolume = false
					return http.StatusOK, "<DeleteVolumeResponse/>", nil
				default:
					return http.StatusBadRequest, errXML("InvalidAction"), nil
				}
			})
			conformance.CheckLifecycle(t, l, req, lost)
			if creates != 1 {
				t.Fatalf("created %d times for one ledger intent", creates)
			}
		})
	}
}
