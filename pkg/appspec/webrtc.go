package appspec

import (
	"errors"
	"strings"
)

// WebRTC is the optional media section of a WebRTC app (CORE-03b). Signaling stays app-owned
// and travels as an opaque WebSocket on the app's existing path and port. The app binds its ICE
// UDP socket on ICEUDPPort inside the container; the platform publishes it and supplies the
// address and port the app must advertise as its host candidate. Specs without the section
// keep their canonical digest.
type WebRTC struct {
	// ICEUDPPort is the container UDP port the app binds for ICE, 1-65535. The platform
	// supplies SEMA_WEBRTC_ADVERTISED_ADDRESS and SEMA_WEBRTC_ADVERTISED_PORT to advertise.
	ICEUDPPort int `json:"ice_udp_port"`
}

// Launch environment the platform supplies to a WebRTC app. Apps advertise exactly
// WebRTCAdvertisedAddressEnv and WebRTCAdvertisedPortEnv and bind WebRTCICEPortEnv.
const (
	WebRTCICEPortEnv           = "SEMA_WEBRTC_ICE_UDP_PORT"
	WebRTCAdvertisedAddressEnv = "SEMA_WEBRTC_ADVERTISED_ADDRESS"
	WebRTCAdvertisedPortEnv    = "SEMA_WEBRTC_ADVERTISED_PORT"
)

// webrtcEnvPrefix is reserved for platform-supplied WebRTC launch values.
const webrtcEnvPrefix = "SEMA_WEBRTC_"

func (w WebRTC) validate(protocol string, env []string) error {
	if protocol != "webrtc" {
		return errors.New("app spec: the webrtc section requires protocol webrtc")
	}
	if w.ICEUDPPort < 1 || w.ICEUDPPort > 65535 {
		return errors.New("app spec: webrtc ice_udp_port must be 1-65535")
	}
	for _, item := range env {
		if strings.HasPrefix(item, webrtcEnvPrefix) {
			return errors.New("app spec: env names starting with " + webrtcEnvPrefix + " are supplied by the platform")
		}
	}
	return nil
}

// ValidateHosted applies the hosted transport requirements on top of Validate. Hosted WebRTC
// needs the media section so the platform can publish and advertise the ICE UDP port.
func (s Spec) ValidateHosted() error {
	if err := s.Validate(); err != nil {
		return err
	}
	if s.Protocol == "webrtc" && s.WebRTC == nil {
		return errors.New("app spec: hosted webrtc apps require the webrtc section with ice_udp_port")
	}
	return nil
}
