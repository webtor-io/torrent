package torrent

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/go-quicktest/qt"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/internal/testutil"
	"github.com/anacrolix/torrent/metainfo"
	pp "github.com/anacrolix/torrent/peer_protocol"
)

// Connects to cl as a peer that claims a metadata size, and sends what serve returns for the pieces
// it's asked for. Returns a channel that's closed with the conn.
func connectMetadataPeer(t *testing.T, cl *Client, ih metainfo.Hash, id byte, size int, serve func(piece int) []byte) <-chan struct{} {
	c, err := net.Dial("tcp", cl.ListenAddrs()[0].String())
	qt.Assert(t, qt.IsNil(err))
	t.Cleanup(func() { c.Close() })
	_, err = pp.Handshake(context.Background(), c, &ih, [20]byte{id}, pp.NewPeerExtensionBytes(pp.ExtensionBitLtep, pp.ExtensionBitFast))
	qt.Assert(t, qt.IsNil(err))
	_, err = c.Write(append(pp.Message{
		Type: pp.Extended,
		ExtendedPayload: bencode.MustMarshal(pp.ExtendedHandshakeMessage{
			M:            map[pp.ExtensionName]pp.ExtensionNumber{pp.ExtensionNameMetadata: 1},
			MetadataSize: size,
		}),
	}.MustMarshalBinary(), pp.Message{Type: pp.HaveNone}.MustMarshalBinary()...))
	qt.Assert(t, qt.IsNil(err))
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		dec := pp.Decoder{R: bufio.NewReader(c), MaxLength: 1 << 20}
		var metadataId pp.ExtensionNumber
		for {
			var m pp.Message
			if dec.Decode(&m) != nil {
				return
			}
			if m.Type != pp.Extended {
				continue
			}
			if m.ExtendedID == pp.HandshakeExtendedID {
				var hs pp.ExtendedHandshakeMessage
				bencode.Unmarshal(m.ExtendedPayload, &hs)
				metadataId = hs.M[pp.ExtensionNameMetadata]
				continue
			}
			var req pp.ExtendedMetadataRequestMsg
			bencode.Unmarshal(m.ExtendedPayload, &req)
			data := serve(req.Piece)
			if data == nil {
				continue
			}
			c.Write(pp.Message{
				Type:       pp.Extended,
				ExtendedID: metadataId,
				ExtendedPayload: append(bencode.MustMarshal(pp.ExtendedMetadataRequestMsg{
					Piece:     req.Piece,
					TotalSize: size,
					Type:      pp.DataMetadataExtensionMsgType,
				}), data...),
			}.MustMarshalBinary())
		}
	}()
	return closed
}

// One good peer is enough to get the info, whatever another one claims and sends.
func TestMetadataWithLyingPeer(t *testing.T) {
	const piece = 1 << 14
	infoBytes := bencode.MustMarshal(metainfo.Info{
		Name: "a", PieceLength: piece, Length: 1000 * piece, Pieces: make([]byte, 1000*metainfo.HashSize),
	})
	size := len(infoBytes)
	qt.Assert(t, qt.Equals(metadataPieceCount(size), 2))
	// Has all of its pieces except the given one.
	allBut := func(missing int) func(int) []byte {
		return func(i int) []byte {
			if i == missing {
				return nil
			}
			return make([]byte, piece)
		}
	}
	for name, liar := range map[string]struct {
		size  int
		serve func(int) []byte
	}{
		"silent":                       {size + 1, func(int) []byte { return nil }},
		"wrong size, incomplete":       {size + 1, allBut(1)},
		"more pieces, incomplete":      {2*piece + 1, allBut(2)},
		"wrong size, complete":         {2 * piece, allBut(-1)},
		"right size, only first piece": {size, allBut(1)},
		"right size, only last piece": {size, func(i int) []byte {
			if i == 0 {
				return nil
			}
			return make([]byte, size-piece)
		}},
	} {
		for _, liarFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("%v/first=%v", name, liarFirst), func(t *testing.T) {
				t.Parallel()
				cfg := TestingConfig(t)
				cfg.DisableUTP = true
				cfg.DisableIPv6 = true
				cl, err := NewClient(cfg)
				qt.Assert(t, qt.IsNil(err))
				defer cl.Close()
				ih := metainfo.HashBytes(infoBytes)
				tt, _ := cl.AddTorrentInfoHash(ih)
				// The good peer sends its last piece only when released.
				release := make(chan struct{})
				var good <-chan struct{}
				connect := map[bool]func(){
					true: func() { connectMetadataPeer(t, cl, ih, 1, liar.size, liar.serve) },
					false: func() {
						good = connectMetadataPeer(t, cl, ih, 2, size, func(i int) []byte {
							if i == 1 {
								<-release
							}
							return infoBytes[i*piece : min(size, (i+1)*piece)]
						})
					},
				}
				connect[liarFirst]()
				time.Sleep(100 * time.Millisecond)
				connect[!liarFirst]()
				time.Sleep(100 * time.Millisecond)
				close(release)
				select {
				case <-tt.GotInfo():
				case <-good:
					t.Fatal("good peer dropped")
				case <-time.After(5 * time.Second):
					t.Fatal("no info")
				}
			})
		}
	}
}

// A peer that only sends bad metadata isn't asked forever.
func TestBadMetadataPeerDropped(t *testing.T) {
	cl := newTestingClient(t)
	ih := metainfo.Hash{1}
	cl.AddTorrentInfoHash(ih)
	select {
	case <-connectMetadataPeer(t, cl, ih, 1, 100, func(int) []byte { return make([]byte, 100) }):
	case <-time.After(5 * time.Second):
		t.Fatal("still connected")
	}
}

// Peers that come and go don't leave their metadata pieces behind.
func TestMetadataPiecesOfClosedConns(t *testing.T) {
	cl := newTestingClient(t)
	tt, _ := cl.AddTorrentInfoHash(metainfo.Hash{1})
	cl.lock()
	defer cl.unlock()
	for _, perConn := range []bool{false, true} {
		tt.metadataPerConn = perConn
		for i := range 10 {
			c := cl.newConnection(nil, newConnectionOpts{network: "test"})
			c.setTorrent(tt)
			c.peerMetadataSize = 1<<15 + i
			tt.conns[c] = struct{}{}
			qt.Assert(t, qt.IsNil(tt.gotMetadataPiece(c, 0, make([]byte, 1<<14))))
			c.closed.Set()
			tt.deletePeerConn(c)
		}
		// One is kept, for peers that don't stay for long.
		qt.Check(t, qt.HasLen(tt.partialMetadata, 1))
	}
}

// Peers can't make us hold any amount of metadata, and the ones with the most have to go first.
func TestMetadataPiecesLimit(t *testing.T) {
	defer func(old int) { maxPartialMetadata = old }(maxPartialMetadata)
	const piece = 1 << 14
	maxPartialMetadata = 20 * piece
	cl := newTestingClient(t)
	tt, _ := cl.AddTorrentInfoHash(metainfo.Hash{1})
	cl.lock()
	defer cl.unlock()
	newConn := func(size int) *PeerConn {
		c := cl.newConnection(nil, newConnectionOpts{network: "test"})
		c.setTorrent(tt)
		c.peerMetadataSize = size
		tt.conns[c] = struct{}{}
		return c
	}
	good := newConn(2 * piece)
	// A message can have anything between its header and the piece.
	message := make([]byte, 10*piece)
	qt.Assert(t, qt.IsNil(tt.gotMetadataPiece(good, 0, message[9*piece:])))
	message[9*piece] = 1
	qt.Check(t, qt.Equals(tt.partialMetadata[good.metadataKey()].pieces[0][0], 0), qt.Commentf("message kept"))
	for i := range 10 {
		c := newConn(100*piece + i)
		for index := range 10 {
			if c.closed.IsSet() {
				break
			}
			// The same piece again takes no more memory.
			for range 2 {
				qt.Assert(t, qt.IsNil(tt.gotMetadataPiece(c, index, message[:piece])))
			}
		}
		total := 0
		for _, partial := range tt.partialMetadata {
			for _, p := range partial.pieces {
				total += len(p)
			}
		}
		qt.Check(t, qt.IsTrue(total <= maxPartialMetadata), qt.Commentf("%v", total))
	}
	qt.Check(t, qt.IsFalse(good.closed.IsSet()))
	qt.Check(t, qt.IsTrue(len(tt.conns) < 11))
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
