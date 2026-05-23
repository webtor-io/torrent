package torrent

import (
	"bytes"
	"testing"

	pp "github.com/anacrolix/torrent/peer_protocol"
	"github.com/go-quicktest/qt"
)

// A peer can send v2 hash messages before we have the info. That must end the conn, not the process.
func TestHashMessagesBeforeInfo(t *testing.T) {
	for _, tc := range []struct {
		msg pp.Message
		err string
	}{
		{pp.Message{Type: pp.HashRequest, Length: 1}, "torrent has no v2 metadata"},
		{pp.Message{Type: pp.Hashes, Length: 1, Hashes: make([][32]byte, 1)}, "received unsolicited hashes message.*"},
	} {
		t.Run(tc.msg.Type.String(), func(t *testing.T) {
			cl := newTestingClient(t)
			c := cl.newConnection(nil, newConnectionOpts{network: "io.Pipe"})
			c.setTorrent(cl.newTorrentForTesting())
			c.r = bytes.NewReader(tc.msg.MustMarshalBinary())
			cl.lock()
			defer cl.unlock()
			qt.Check(t, qt.ErrorMatches(c.mainReadLoop(), tc.err))
		})
	}
}
