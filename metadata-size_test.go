package torrent

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-quicktest/qt"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/internal/testutil"
	"github.com/anacrolix/torrent/metainfo"
	pp "github.com/anacrolix/torrent/peer_protocol"
)

type metadataTestPeer struct {
	size int
	// Sizes to claim instead in the handshake, and in one more after each request that got no answer.
	claims []int
	// Returns the data for a piece, nil for no answer, or empty for a reject.
	serve func(piece int) []byte
	// Sends each piece twice.
	twice bool
	// Closes the conn after sending this many pieces, if not 0.
	closeAfter int
}

// Connects to cl. Returns a channel that's closed with the conn.
func (p metadataTestPeer) connect(t *testing.T, cl *Client, ih metainfo.Hash, id byte) <-chan struct{} {
	c, err := net.Dial("tcp", cl.ListenAddrs()[0].String())
	qt.Assert(t, qt.IsNil(err))
	t.Cleanup(func() { c.Close() })
	_, err = pp.Handshake(context.Background(), c, &ih, [20]byte{id}, pp.NewPeerExtensionBytes(pp.ExtensionBitLtep, pp.ExtensionBitFast))
	qt.Assert(t, qt.IsNil(err))
	claims := p.claims
	if claims == nil {
		claims = []int{p.size}
	}
	writeHandshake := func() {
		c.Write(pp.Message{
			Type: pp.Extended,
			ExtendedPayload: bencode.MustMarshal(pp.ExtendedHandshakeMessage{
				M:            map[pp.ExtensionName]pp.ExtensionNumber{pp.ExtensionNameMetadata: 1},
				MetadataSize: claims[0],
			}),
		}.MustMarshalBinary())
		claims = claims[1:]
	}
	writeHandshake()
	c.Write(pp.Message{Type: pp.HaveNone}.MustMarshalBinary())
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		dec := pp.Decoder{R: bufio.NewReader(c), MaxLength: 1 << 20}
		var metadataId pp.ExtensionNumber
		sent := 0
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
			data := p.serve(req.Piece)
			if data == nil {
				if len(claims) != 0 {
					writeHandshake()
				}
				continue
			}
			msgType := pp.DataMetadataExtensionMsgType
			if len(data) == 0 {
				msgType = pp.RejectMetadataExtensionMsgType
			}
			msg := pp.Message{
				Type:       pp.Extended,
				ExtendedID: metadataId,
				ExtendedPayload: append(bencode.MustMarshal(pp.ExtendedMetadataRequestMsg{
					Piece:     req.Piece,
					TotalSize: p.size,
					Type:      msgType,
				}), data...),
			}.MustMarshalBinary()
			if p.twice {
				msg = append(msg, msg...)
			}
			c.Write(msg)
			if len(data) != 0 {
				sent++
			}
			if sent != 0 && sent == p.closeAfter {
				c.(*net.TCPConn).CloseWrite()
				io.Copy(io.Discard, c)
				return
			}
		}
	}()
	return closed
}

func infoBytesForTesting(t *testing.T, metadataPieces int) []byte {
	numPieces := metadataPieces*(1<<14)/metainfo.HashSize - 10
	b := bencode.MustMarshal(metainfo.Info{
		Name:        "a",
		PieceLength: 1 << 14,
		Length:      int64(numPieces) << 14,
		// Not zeros, which the tests send as bad metadata.
		Pieces: bytes.Repeat([]byte{1}, numPieces*metainfo.HashSize),
	})
	qt.Assert(t, qt.Equals(metadataPieceCount(len(b)), metadataPieces))
	return b
}

// One good peer is enough to get the info, whatever another one claims and sends.
func TestMetadataWithLyingPeer(t *testing.T) {
	const piece = 1 << 14
	infoBytes := infoBytesForTesting(t, 2)
	size := len(infoBytes)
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
					true: func() { metadataTestPeer{size: liar.size, serve: liar.serve}.connect(t, cl, ih, 1) },
					false: func() {
						good = metadataTestPeer{size: size, serve: func(i int) []byte {
							if i == 1 {
								<-release
							}
							return infoBytes[i*piece : min(size, (i+1)*piece)]
						}}.connect(t, cl, ih, 2)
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

// Peers that don't send all of the metadata, or not at once, still help.
func TestMetadataFromUnreliablePeers(t *testing.T) {
	const piece = 1 << 14
	infoBytes := infoBytesForTesting(t, 6)
	size := len(infoBytes)
	serve := func(i int) []byte { return infoBytes[i*piece : min(size, (i+1)*piece)] }
	junk := func(i int) []byte { return make([]byte, len(serve(i))) }
	leavesEarly := metadataTestPeer{size: size, serve: serve, closeAfter: 3}
	for name, peers := range map[string][]metadataTestPeer{
		"leave early": {leavesEarly},
		"leave early, after one with a bad piece": {{size: size, serve: junk, closeAfter: 1}, leavesEarly},
		"leave early, after one with a wrong size": {
			{size: 2 * piece, serve: func(int) []byte { return make([]byte, piece) }, closeAfter: 1}, leavesEarly,
		},
		"no size":               {{size: size, serve: serve, claims: []int{0}}},
		"a wrong size at first": {{size: size, serve: serve, claims: []int{2 * piece}}},
		"no size and no answer at first": {{size: size, claims: []int{0, size}, serve: func() func(int) []byte {
			asked := false
			return func(i int) []byte {
				if !asked {
					asked = true
					return nil
				}
				return serve(i)
			}
		}()}},
		"rejects all but one at first": {{size: size, serve: func() func(int) []byte {
			rejected := map[int]bool{0: true}
			return func(i int) []byte {
				if !rejected[i] {
					rejected[i] = true
					return []byte{}
				}
				return serve(i)
			}
		}()}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := TestingConfig(t)
			cfg.DisableUTP = true
			cfg.DisableIPv6 = true
			cl, err := NewClient(cfg)
			qt.Assert(t, qt.IsNil(err))
			defer cl.Close()
			ih := metainfo.HashBytes(infoBytes)
			tt, _ := cl.AddTorrentInfoHash(ih)
			for i := range 50 {
				p := peers[min(i, len(peers)-1)]
				closed := p.connect(t, cl, ih, byte(i))
				select {
				case <-tt.GotInfo():
					return
				case <-closed:
				case <-time.After(3 * time.Second):
					t.Fatal("no info")
				}
			}
			t.Fatal("no info")
		})
	}
}

// Two peers that each only answer for one half have to send it again if a bad piece spoiled it.
func TestMetadataFromPeersWithHalf(t *testing.T) {
	const piece = 1 << 14
	infoBytes := infoBytesForTesting(t, 6)
	size := len(infoBytes)
	cl := newTestingClient(t)
	ih := metainfo.HashBytes(infoBytes)
	tt, _ := cl.AddTorrentInfoHash(ih)
	<-metadataTestPeer{size: size, closeAfter: 1, serve: func(i int) []byte {
		return make([]byte, min(piece, size-i*piece))
	}}.connect(t, cl, ih, 1)
	for half := range 2 {
		metadataTestPeer{size: size, serve: func(i int) []byte {
			if i/3 != half {
				return nil
			}
			return infoBytes[i*piece : min(size, (i+1)*piece)]
		}}.connect(t, cl, ih, byte(2+half))
	}
	select {
	case <-tt.GotInfo():
	case <-time.After(5 * time.Second):
		t.Fatal("no info")
	}
}

// A peer that got the metadata after it connected is asked again once another one has it.
func TestMetadataFromPeerThatGotItLater(t *testing.T) {
	infoBytes := infoBytesForTesting(t, 1)
	cl := newTestingClient(t)
	ih := metainfo.HashBytes(infoBytes)
	tt, _ := cl.AddTorrentInfoHash(ih)
	asked := make(chan struct{}, 1)
	var hasInfo atomic.Bool
	metadataTestPeer{size: len(infoBytes), claims: []int{0}, serve: func(int) []byte {
		if hasInfo.Load() {
			return infoBytes
		}
		asked <- struct{}{}
		return []byte{}
	}}.connect(t, cl, ih, 1)
	<-asked
	time.Sleep(50 * time.Millisecond)
	hasInfo.Store(true)
	metadataTestPeer{size: len(infoBytes), serve: func(int) []byte { return nil }}.connect(t, cl, ih, 2)
	select {
	case <-tt.GotInfo():
	case <-time.After(5 * time.Second):
		t.Fatal("no info")
	}
}

// If we ask a peer again that didn't answer, it may answer both requests.
func TestMetadataPiecesSentTwice(t *testing.T) {
	const piece = 1 << 14
	infoBytes := infoBytesForTesting(t, 3)
	size := len(infoBytes)
	cl := newTestingClient(t)
	ih := metainfo.HashBytes(infoBytes)
	tt, _ := cl.AddTorrentInfoHash(ih)
	closed := metadataTestPeer{size: size, twice: true, serve: func(i int) []byte {
		return infoBytes[i*piece : min(size, (i+1)*piece)]
	}}.connect(t, cl, ih, 1)
	select {
	case <-tt.GotInfo():
	case <-closed:
		t.Fatal("dropped")
	case <-time.After(5 * time.Second):
		t.Fatal("no info")
	}
}

// A peer that only sends bad metadata isn't asked forever.
func TestBadMetadataPeerDropped(t *testing.T) {
	cl := newTestingClient(t)
	ih := metainfo.Hash{1}
	cl.AddTorrentInfoHash(ih)
	select {
	case <-metadataTestPeer{size: 100, serve: func(int) []byte { return make([]byte, 100) }}.connect(t, cl, ih, 1):
	case <-time.After(5 * time.Second):
		t.Fatal("still connected")
	}
}

// A peer that rejects all requests isn't asked again.
func TestMetadataRejectingPeer(t *testing.T) {
	cl := newTestingClient(t)
	ih := metainfo.Hash{1}
	cl.AddTorrentInfoHash(ih)
	var requests atomic.Int32
	metadataTestPeer{size: 2 << 14, serve: func(int) []byte {
		requests.Add(1)
		return []byte{}
	}}.connect(t, cl, ih, 1)
	time.Sleep(200 * time.Millisecond)
	qt.Check(t, qt.Equals(requests.Load(), 2))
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
	// The first to go are pieces that no conn claims the size of.
	gone := newConn(piece + 1)
	qt.Assert(t, qt.IsNil(tt.gotMetadataPiece(gone, 0, make([]byte, piece))))
	gone.closed.Set()
	tt.deletePeerConn(gone)
	good := newConn(2 * piece)
	// A message can have anything between its header and the piece.
	message := make([]byte, 10*piece)
	qt.Assert(t, qt.IsNil(tt.gotMetadataPiece(good, 0, message[9*piece:])))
	message[9*piece] = 1
	qt.Check(t, qt.Equals(tt.partialMetadata[metadataKey{size: 2 * piece}].pieces[0][0], 0), qt.Commentf("message kept"))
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
	qt.Check(t, qt.IsNil(tt.partialMetadata[metadataKey{size: piece + 1}]))
	// Nor by claiming another size for each piece.
	c := newConn(0)
	for i := range 100 {
		c.peerMetadataSize = 1000*piece + i + 1
		qt.Assert(t, qt.IsNil(tt.gotMetadataPiece(c, 1000, make([]byte, i+1))))
	}
	qt.Check(t, qt.IsTrue(len(tt.partialMetadata) <= 2*len(tt.conns)+10), qt.Commentf("%v", len(tt.partialMetadata)))
	qt.Check(t, qt.IsFalse(good.closed.IsSet()))
	qt.Check(t, qt.IsFalse(c.closed.IsSet()))
	// What was put together for a conn alone goes with it.
	tt.metadataPerConn = true
	qt.Assert(t, qt.IsNil(tt.gotMetadataPiece(good, 0, message[:piece])))
	qt.Check(t, qt.IsNotNil(tt.partialMetadata[metadataKey{2 * piece, good}]))
	good.closed.Set()
	tt.deletePeerConn(good)
	qt.Check(t, qt.IsNil(tt.partialMetadata[metadataKey{2 * piece, good}]))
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
