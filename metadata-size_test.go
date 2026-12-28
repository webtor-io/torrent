package torrent

import (
	"bufio"
	"context"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"github.com/go-quicktest/qt"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/internal/testutil"
	"github.com/anacrolix/torrent/metainfo"
	pp "github.com/anacrolix/torrent/peer_protocol"
)

// Connects to cl as a peer that claims a metadata size, and never answers requests for it.
func connectSilentMetadataPeer(t *testing.T, cl *Client, ih metainfo.Hash, size int) {
	c, err := net.Dial("tcp", cl.ListenAddrs()[0].String())
	qt.Assert(t, qt.IsNil(err))
	t.Cleanup(func() { c.Close() })
	_, err = pp.Handshake(context.Background(), c, &ih, [20]byte{1}, pp.NewPeerExtensionBytes(pp.ExtensionBitLtep, pp.ExtensionBitFast))
	qt.Assert(t, qt.IsNil(err))
	_, err = c.Write(append(pp.Message{
		Type: pp.Extended,
		ExtendedPayload: bencode.MustMarshal(pp.ExtendedHandshakeMessage{
			M:            map[pp.ExtensionName]pp.ExtensionNumber{pp.ExtensionNameMetadata: 1},
			MetadataSize: size,
		}),
	}.MustMarshalBinary(), pp.Message{Type: pp.HaveNone}.MustMarshalBinary()...))
	qt.Assert(t, qt.IsNil(err))
	go io.Copy(io.Discard, c)
}

// A peer that claims a wrong metadata size and never sends anything counted as much as one that
// serves the metadata. If it came first, a magnet with one good peer never got its info.
func TestMetadataSizeOfServingPeerWins(t *testing.T) {
	cfg := TestingConfig(t)
	cfg.Seed = true
	dir, mi := testutil.GreetingTestTorrent()
	defer os.RemoveAll(dir)
	cfg.DataDir = dir
	seeder, err := NewClient(cfg)
	qt.Assert(t, qt.IsNil(err))
	defer seeder.Close()
	st, err := seeder.AddTorrent(mi)
	qt.Assert(t, qt.IsNil(err))
	// It doesn't take conns without data to give.
	st.VerifyData()

	cfg = TestingConfig(t)
	// A single conn to the seeder, or it has two votes.
	cfg.DisableUTP = true
	cfg.DisableIPv6 = true
	cl, err := NewClient(cfg)
	qt.Assert(t, qt.IsNil(err))
	defer cl.Close()
	tt, _ := cl.AddTorrentInfoHash(mi.HashInfoBytes())
	wrongSize := len(mi.InfoBytes) + 1
	connectSilentMetadataPeer(t, cl, mi.HashInfoBytes(), wrongSize)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		cl.rLock()
		size := tt.metadataSize()
		cl.rUnlock()
		if size == wrongSize {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("metadata size %v, want %v", size, wrongSize)
		}
	}
	tt.AddClientPeer(seeder)
	select {
	case <-tt.GotInfo():
	case <-time.After(5 * time.Second):
		t.Fatal("no info")
	}
}

// What other peers claimed isn't passed on as our own claim: clients without the info kept a wrong
// size alive between them.
func TestHandshakeMetadataSizeNeedsInfo(t *testing.T) {
	for _, haveInfo := range []bool{false, true} {
		cl := newTestingClient(t)
		mi := testutil.GreetingMetaInfo()
		tt, _ := cl.AddTorrentInfoHash(mi.HashInfoBytes())
		c := cl.newConnection(nil, newConnectionOpts{
			network:    "io.Pipe",
			remoteAddr: &net.TCPAddr{IP: net.IPv4(1, 2, 3, 4), Port: 1},
		})
		c.setTorrent(tt)
		c.initMessageWriter()
		c.LocalLtepProtocolMap = &cl.defaultLocalLtepProtocolMap
		c.PeerExtensionBytes = pp.NewPeerExtensionBytes(pp.ExtensionBitLtep)
		cl.lock()
		want := 0
		if haveInfo {
			want = len(mi.InfoBytes)
			qt.Assert(t, qt.IsNil(tt.setInfoBytesLocked(mi.InfoBytes)))
		} else {
			qt.Assert(t, qt.IsNil(tt.setMetadataSize(123)))
		}
		c.sendInitialMessages()
		cl.unlock()
		var msg pp.Message
		dec := pp.Decoder{R: bufio.NewReader(c.messageWriter.writeBuffer), MaxLength: 1 << 20}
		qt.Assert(t, qt.IsNil(dec.Decode(&msg)))
		var hs pp.ExtendedHandshakeMessage
		qt.Assert(t, qt.IsNil(bencode.Unmarshal(msg.ExtendedPayload, &hs)))
		qt.Check(t, qt.Equals(hs.MetadataSize, want))
	}
}
