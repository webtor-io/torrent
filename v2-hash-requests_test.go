package torrent

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-quicktest/qt"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	pp "github.com/anacrolix/torrent/peer_protocol"
	infohash_v2 "github.com/anacrolix/torrent/types/infohash-v2"
)

// Downloads a v2 torrent without its piece layers from a peer, and counts the requests for them. It
// has the files that used to be asked for again and again or to stay without hashes: one after a
// single-piece file, two with the same content, and one with 512n+1 pieces.
func TestV2PieceHashesRequestedOnce(t *testing.T) {
	const pieceLen = 1 << 14
	seedCfg := TestingConfig(t)
	seedCfg.Seed = true
	seedCfg.MaxAllocPeerRequestDataPerConn = NewDefaultClientConfig().MaxAllocPeerRequestDataPerConn
	var hashRequests atomic.Int32
	seedCfg.Callbacks.ReadMessage = func(_ *PeerConn, m *pp.Message) {
		if m.Type == pp.HashRequest {
			hashRequests.Add(1)
		}
	}
	dir := filepath.Join(seedCfg.DataDir, "v2")
	qt.Assert(t, qt.IsNil(os.Mkdir(dir, 0o755)))
	tree := metainfo.FileTree{Dir: map[string]metainfo.FileTree{}}
	layers := map[string]string{}
	add := func(name string, data []byte) {
		qt.Assert(t, qt.IsNil(os.WriteFile(filepath.Join(dir, name), data, 0o644)))
		root, layer := v2FileHashes(data, pieceLen)
		tree.Dir[name] = metainfo.FileTree{File: metainfo.FileTreeFile{
			Length:     int64(len(data)),
			PiecesRoot: string(root[:]),
		}}
		if layer != nil {
			layers[string(root[:])] = string(layer)
		}
	}
	random := func(pieces int) []byte {
		b := make([]byte, pieces*pieceLen)
		rand.Read(b)
		return b
	}
	add("a", random(1))
	same := random(20)
	add("b", same)
	add("c", same)
	add("d", random(513))
	infoBytes := bencode.MustMarshal(&metainfo.Info{MetaVersion: 2, PieceLength: pieceLen, Name: "v2", FileTree: tree})
	infoHash := infohash_v2.HashBytes(infoBytes)
	addTo := func(cl *Client) *Torrent {
		tt, _ := cl.AddTorrentOpt(AddTorrentOpts{InfoHash: *infoHash.ToShort()})
		qt.Assert(t, qt.IsNil(tt.SetInfoBytes(infoBytes)))
		return tt
	}

	seeder, err := NewClient(seedCfg)
	qt.Assert(t, qt.IsNil(err))
	defer seeder.Close()
	st := addTo(seeder)
	qt.Assert(t, qt.HasLen(st.AddPieceLayers(layers), 0))
	st.VerifyData()
	leecher, err := NewClient(TestingConfig(t))
	qt.Assert(t, qt.IsNil(err))
	defer leecher.Close()
	lt := addTo(leecher)
	lt.DownloadAll()
	lt.AddClientPeer(seeder)
	select {
	case <-lt.Complete().On():
	case <-time.After(20 * time.Second):
		t.Fatalf("%v of %v bytes, %v hash requests", lt.BytesCompleted(), lt.Length(), hashRequests.Load())
	}
	// One for b and c, two for d. There can be a few conns.
	qt.Check(t, qt.IsTrue(hashRequests.Load() <= int32(3*4)), qt.Commentf("%v hash requests", hashRequests.Load()))
}
