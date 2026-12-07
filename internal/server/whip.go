package server

import (
	"github.com/deepch/vdk/format/whip"

	"github.com/deepch/WHIPtoHLS/internal/config"
)

// errCodecChanged is returned by ReadPacket when the publisher's SPS/PPS
// changed; Streams then has the new codecs.
var errCodecChanged = whip.ErrCodecChanged

// newWHIP is the WHIP endpoint from vdk format/whip. Tokens are checked by
// the server before a request gets here, per stream, so the endpoint
// itself has none.
func newWHIP(c config.Server, onPublish func(Session)) WHIP {
	opts := whip.Options{
		OnPublish:     func(s *whip.Session) { onPublish(s) },
		NoDefaultSTUN: true, // config.json ice_servers is the whole list
		ICECandidates: c.ICECandidates,
		PortMin:       c.WebRTCPortMin,
		PortMax:       c.WebRTCPortMax,
		// A segment ends only at a key frame. Browsers send one only when
		// asked, so ask once per segment.
		KeyFrameInterval: seconds(c.SegmentDuration),
	}
	if len(c.ICEServers) > 0 {
		opts.ICEServers = []whip.ICEServer{{URLs: c.ICEServers, Username: c.ICEUsername, Credential: c.ICECredential}}
	}
	return whip.NewServer(opts)
}
