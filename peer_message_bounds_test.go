package torrent

import (
	"bytes"
	"math"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/anacrolix/torrent/bencode"
	pp "github.com/anacrolix/torrent/peer_protocol"
)

// The metadata size in an extended handshake matters before we have the info: a magnet resolve.
func TestPeerMetadataSizeBounds(t *testing.T) {
	for _, size := range []int{math.MinInt64, -1 << 32, -1, 1<<32 + 1, math.MaxInt64} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			cl := newTestingClient(t)
			c := cl.newConnection(nil, newConnectionOpts{network: "io.Pipe"})
			c.setTorrent(cl.newTorrentForTesting())
			c.r = bytes.NewReader(pp.Message{
				Type:            pp.Extended,
				ExtendedID:      pp.HandshakeExtendedID,
				ExtendedPayload: bencode.MustMarshal(pp.ExtendedHandshakeMessage{MetadataSize: size}),
			}.MustMarshalBinary())
			cl.lock()
			defer cl.unlock()
			require.ErrorContains(t, c.mainReadLoop(), "bad size")
			require.Empty(t, c.t.metadataBytes)
		})
	}
}

// Indexes in peer messages are not trusted: a bad one must cost the peer its connection or get a
// reject, not take the process down.
func TestPeerMessageIndexBounds(t *testing.T) {
	info := v2InfoForTesting(1)
	metadata := func(msgType pp.ExtendedMetadataRequestMsgType, piece int) pp.Message {
		return pp.Message{
			Type:       pp.Extended,
			ExtendedID: 1, // The first in the default LocalLtepProtocolMap.
			ExtendedPayload: append(bencode.MustMarshal(pp.ExtendedMetadataRequestMsg{
				Piece: piece, TotalSize: 1, Type: msgType,
			}), 'x'),
		}
	}
	for _, tc := range []struct {
		name string
		msg  func(root [32]byte) pp.Message
		err  string
	}{
		{"MetadataDataNegative", func([32]byte) pp.Message {
			return metadata(pp.DataMetadataExtensionMsgType, -1)
		}, "bad metadata piece index -1"},
		{"MetadataRequestNegative", func([32]byte) pp.Message {
			return metadata(pp.RequestMetadataExtensionMsgType, -1)
		}, "bad metadata piece index -1"},
		{"MetadataRequestOverflow", func([32]byte) pp.Message {
			return metadata(pp.RequestMetadataExtensionMsgType, math.MaxInt64>>14+1)
		}, "EOF"}, // Rejected, and the connection goes on to the next message.
		{"HashesProofLayers", func(root [32]byte) pp.Message {
			return pp.Message{Type: pp.Hashes, PiecesRoot: root, ProofLayers: 1}
		}, "proof layers not supported"},
		{"HashesIndex", func(root [32]byte) pp.Message {
			return pp.Message{Type: pp.Hashes, PiecesRoot: root, Index: math.MaxUint32}
		}, "hash index 4294967295 is past file piece count"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cl := newTestingClient(t)
			c := cl.newConnection(nil, newConnectionOpts{network: "io.Pipe"})
			c.setTorrent(cl.newTorrentForTesting())
			require.NoError(t, c.t.setInfoUnlocked(info))
			c.initMessageWriter()
			c.LocalLtepProtocolMap = &cl.defaultLocalLtepProtocolMap
			msg := tc.msg((*c.t.files)[0].piecesRoot.Unwrap())
			c.r = bytes.NewReader(msg.MustMarshalBinary())
			// Hashes are only accepted if we asked for them.
			c.sentHashRequests = map[hashRequest]struct{}{hashRequestFromMessage(msg): {}}
			cl.lock()
			defer cl.unlock()
			require.ErrorContains(t, c.mainReadLoop(), tc.err)
		})
	}
}
