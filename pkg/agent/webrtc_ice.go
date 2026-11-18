package agent

import (
	"errors"
	"fmt"
	"net"
	"strconv"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// WebRTC media publication (CORE-03b). The app binds its declared ICE UDP port inside the
// container. The agent publishes that port on the worker's advertised address and supplies the
// address and port the app must advertise as its host candidate. Signaling stays an opaque
// WebSocket on the app's path; the platform never rewrites SDP or inspects media.

// egressForwarderUDPPort is the forwarder's UDP listener on an egress-isolated replica.
const egressForwarderUDPPort = 9001

// ICEBinding is the operator-owned UDP publication of a WebRTC app's ICE port.
type ICEBinding struct {
	// AdvertisedAddress is the worker IP the app advertises; the UDP port is bound on it.
	AdvertisedAddress string
	// HostUDPPort is the worker UDP port that reaches the app's declared ICE port.
	HostUDPPort int
}

func (b ICEBinding) validate() error {
	ip := net.ParseIP(b.AdvertisedAddress)
	if ip == nil || ip.IsUnspecified() || ip.IsMulticast() || ip.String() != b.AdvertisedAddress {
		return errors.New("app replica: ICE advertised address must be a canonical unicast IP")
	}
	if b.HostUDPPort < 1 || b.HostUDPPort > 65535 {
		return errors.New("app replica: ICE host UDP port must be 1-65535")
	}
	return nil
}

// checkICEBinding requires a binding exactly for WebRTC apps that declare an ICE port, and
// only on the Docker launch path, where the platform owns the published port.
func checkICEBinding(spec appspec.Spec, opts AppReplicaOptions, contained bool) (*ICEBinding, error) {
	if spec.WebRTC == nil {
		if opts.ICE != nil {
			return nil, errors.New("app replica: an ICE binding requires the spec's webrtc section")
		}
		return nil, nil
	}
	if opts.ICE == nil {
		return nil, errors.New("app replica: this agent has no ICE UDP port for WebRTC apps")
	}
	if opts.DevCommand || contained {
		return nil, errors.New("app replica: WebRTC ICE publication requires the Docker launch path")
	}
	if err := opts.ICE.validate(); err != nil {
		return nil, err
	}
	binding := *opts.ICE
	return &binding, nil
}

// icePublish maps the worker's advertised UDP port to target inside a container.
func (r *AppReplica) icePublish(target int) []string {
	host := net.JoinHostPort(r.opts.ICE.AdvertisedAddress, strconv.Itoa(r.opts.ICE.HostUDPPort))
	return []string{"--publish", fmt.Sprintf("%s:%d/udp", host, target)}
}

// iceEnv is the launch environment of a WebRTC app with an ICE binding.
func (r *AppReplica) iceEnv() []string {
	if r.opts.ICE == nil {
		return nil
	}
	return []string{
		appspec.WebRTCICEPortEnv + "=" + strconv.Itoa(r.spec.WebRTC.ICEUDPPort),
		appspec.WebRTCAdvertisedAddressEnv + "=" + r.opts.ICE.AdvertisedAddress,
		appspec.WebRTCAdvertisedPortEnv + "=" + strconv.Itoa(r.opts.ICE.HostUDPPort),
	}
}
