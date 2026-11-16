import {waitFor} from "./session.mjs";

// The CPU video fixture accepts one SDP offer with gathered ICE candidates, then sends
// an SDP answer. Use your own negotiation in connectWebRTC for other applications.
export async function prepareFixtureOffer(peer, signal) {
  await peer.setLocalDescription(await peer.createOffer());
  await waitFor(peer, "icegatheringstatechange", () => peer.iceGatheringState === "complete", signal);
}

export async function negotiateFixture(peer, signaling, signal, onOffer = () => {}) {
  const answer = waitFor(signaling, "message", event => event && JSON.parse(event.data), signal);
  const [, description] = await Promise.all([Promise.resolve().then(() => {
    onOffer();
    signaling.send(JSON.stringify(peer.localDescription.toJSON()));
  }), answer]);
  await peer.setRemoteDescription(description);
}
