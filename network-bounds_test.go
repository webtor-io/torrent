package torrent

import (
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-quicktest/qt"

	"github.com/anacrolix/torrent/internal/testutil"
	"github.com/anacrolix/torrent/metainfo"
	pp "github.com/anacrolix/torrent/peer_protocol"
	"github.com/anacrolix/torrent/storage"
)

// Returns a conn on the greeting torrent with the client locked. The torrent has its info if
// haveInfo.
func newNetworkBoundsTestConn(t *testing.T, cfg *ClientConfig, haveInfo bool) (*Torrent, *PeerConn) {
	cl, err := NewClient(cfg)
	qt.Assert(t, qt.IsNil(err))
	t.Cleanup(func() { cl.Close() })
	mi := testutil.GreetingMetaInfo()
	tt, _ := cl.AddTorrentInfoHash(mi.HashInfoBytes())
	cl.lock()
	t.Cleanup(cl.unlock)
	if haveInfo {
		qt.Assert(t, qt.IsNil(tt.setInfoBytesLocked(mi.InfoBytes)))
	}
	ours, theirs := net.Pipe()
	t.Cleanup(func() { theirs.Close() })
	go io.Copy(io.Discard, theirs)
	c := cl.newConnection(ours, newConnectionOpts{network: "test"})
	c.setTorrent(tt)
	c.startMessageWriter()
	t.Cleanup(func() { c.closed.Set() })
	return tt, c
}

// Received chunks must match the request exactly. Oversized or misaligned chunks used to be written
// past the end of the piece, panicking in storage.
func TestReceiveChunkMustMatchRequest(t *testing.T) {
	for _, tc := range []struct {
		name  string
		begin pp.Integer
		len   int
	}{
		{"oversized", 0, 100},
		{"misaligned", 1, 4},
		{"short", 0, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tt, c := newNetworkBoundsTestConn(t, TestingConfig(t), true)
			qt.Assert(t, qt.Equals(tt.pieceLength(0), pp.Integer(5)))
			ri := tt.requestIndexFromRequest(Request{Index: 0})
			c.validReceiveChunks = map[RequestIndex]int{ri: 1}
			err := c.receiveChunk(&pp.Message{
				Type:  pp.Piece,
				Index: 0,
				Begin: tc.begin,
				Piece: make([]byte, tc.len),
			})
			qt.Check(t, qt.IsNotNil(err))
		})
	}
}

// Pieces a peer claims before we have the info may be past the end of the torrent. They must not make
// it a peer with all the pieces: its availability couldn't be taken back when it goes.
func TestPreInfoPiecesPastEnd(t *testing.T) {
	for _, complete := range []bool{false, true} {
		t.Run(map[bool]string{false: "Empty", true: "Complete"}[complete], func(t *testing.T) {
			cfg := TestingConfig(t)
			cfg.DropMutuallyCompletePeers = true
			mi := testutil.GreetingMetaInfo()
			info, err := mi.UnmarshalInfo()
			qt.Assert(t, qt.IsNil(err))
			if complete {
				qt.Assert(t, qt.IsNil(os.WriteFile(
					filepath.Join(cfg.DataDir, info.Name), []byte(testutil.GreetingFileContents), 0o600)))
				pc := storage.NewMapPieceCompletion()
				for i := range info.NumPieces() {
					qt.Assert(t, qt.IsNil(pc.Set(metainfo.PieceKey{InfoHash: mi.HashInfoBytes(), Index: i}, true)))
				}
				cfg.DefaultStorage = storage.NewFileWithCompletion(cfg.DataDir, pc)
			}
			cl, err := NewClient(cfg)
			qt.Assert(t, qt.IsNil(err))
			defer cl.Close()
			tt, _ := cl.AddTorrentInfoHash(mi.HashInfoBytes())
			cl.lock()
			defer cl.unlock()
			c := cl.newConnection(nil, newConnectionOpts{
				network:    "tcp",
				remoteAddr: netip.AddrPortFrom(netip.AddrFrom4([4]byte{1, 2, 3, 4}), 5678),
			})
			c.setTorrent(tt)
			c.initMessageWriter()
			qt.Assert(t, qt.IsNil(tt.addPeerConn(c)))
			// As many pieces as the torrent has: all but piece 0, and one past the end.
			for i := 1; i <= info.NumPieces(); i++ {
				qt.Assert(t, qt.IsNil(c.peerSentHave(i)))
			}
			qt.Assert(t, qt.IsNil(tt.setInfoBytesLocked(mi.InfoBytes)))
			tt.dropConnection(c)
			tt.assertAllPiecesRelativeAvailabilityZero()
		})
	}
}
