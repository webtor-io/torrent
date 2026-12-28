package torrent

import (
	"context"
	"crypto/rand"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-quicktest/qt"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	pp "github.com/anacrolix/torrent/peer_protocol"
	"github.com/anacrolix/torrent/storage"
	infohash_v2 "github.com/anacrolix/torrent/types/infohash-v2"
)

type v2TestTorrent struct {
	infoBytes []byte
	layers    map[string]string
}

// Writes the files to dir and makes a v2-only torrent of them.
func makeV2TestTorrent(t *testing.T, dir string, pieceLen int, files map[string][]byte) (ret v2TestTorrent) {
	qt.Assert(t, qt.IsNil(os.Mkdir(filepath.Join(dir, "v2"), 0o755)))
	tree := metainfo.FileTree{Dir: map[string]metainfo.FileTree{}}
	ret.layers = map[string]string{}
	for name, data := range files {
		qt.Assert(t, qt.IsNil(os.WriteFile(filepath.Join(dir, "v2", name), data, 0o644)))
		root, layer := v2FileHashes(data, pieceLen)
		tree.Dir[name] = metainfo.FileTree{File: metainfo.FileTreeFile{
			Length:     int64(len(data)),
			PiecesRoot: string(root[:]),
		}}
		if layer != nil {
			ret.layers[string(root[:])] = string(layer)
		}
	}
	ret.infoBytes = bencode.MustMarshal(&metainfo.Info{
		MetaVersion: 2,
		PieceLength: int64(pieceLen),
		Name:        "v2",
		FileTree:    tree,
	})
	return
}

func (me v2TestTorrent) addTo(t *testing.T, cl *Client) *Torrent {
	infoHash := infohash_v2.HashBytes(me.infoBytes)
	tt, _ := cl.AddTorrentOpt(AddTorrentOpts{InfoHash: *infoHash.ToShort()})
	qt.Assert(t, qt.IsNil(tt.SetInfoBytes(me.infoBytes)))
	return tt
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

func v2SeederConfig(t *testing.T) *ClientConfig {
	cfg := TestingConfig(t)
	cfg.Seed = true
	cfg.MaxAllocPeerRequestDataPerConn = NewDefaultClientConfig().MaxAllocPeerRequestDataPerConn
	return cfg
}

// Downloads a v2 torrent without its piece layers from a peer, and counts the requests for them. It
// has the files that used to be asked for again and again or to stay without hashes: one after a
// single-piece file, two with the same content, and one with 512n+1 pieces.
func TestV2PieceHashesRequestedOnce(t *testing.T) {
	const pieceLen = 1 << 14
	seedCfg := v2SeederConfig(t)
	var hashRequests atomic.Int32
	seedCfg.Callbacks.ReadMessage = func(_ *PeerConn, m *pp.Message) {
		if m.Type == pp.HashRequest {
			hashRequests.Add(1)
		}
	}
	same := randomBytes(20 * pieceLen)
	torrent := makeV2TestTorrent(t, seedCfg.DataDir, pieceLen, map[string][]byte{
		"a": randomBytes(pieceLen),
		"b": same,
		"c": same,
		"d": randomBytes(513 * pieceLen),
	})
	seeder, err := NewClient(seedCfg)
	qt.Assert(t, qt.IsNil(err))
	defer seeder.Close()
	st := torrent.addTo(t, seeder)
	qt.Assert(t, qt.HasLen(st.AddPieceLayers(torrent.layers), 0))
	st.VerifyData()
	leecher, err := NewClient(TestingConfig(t))
	qt.Assert(t, qt.IsNil(err))
	defer leecher.Close()
	lt := torrent.addTo(t, leecher)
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

// A v2 piece without its hash is pending, but not up for requests. Once it had the hash nothing
// moved it there: a reader that wanted it later found it pending already, and waited forever.
func TestReadV2TorrentAfterAddingPieceLayers(t *testing.T) {
	const pieceLen = 1 << 14
	seedCfg := v2SeederConfig(t)
	data := randomBytes(20*pieceLen + 5)
	torrent := makeV2TestTorrent(t, seedCfg.DataDir, pieceLen, map[string][]byte{"a": data})
	seeder, err := NewClient(seedCfg)
	qt.Assert(t, qt.IsNil(err))
	defer seeder.Close()
	st := torrent.addTo(t, seeder)
	qt.Assert(t, qt.HasLen(st.AddPieceLayers(torrent.layers), 0))
	st.VerifyData()
	leechCfg := TestingConfig(t)
	// The storage knows that it has nothing. Otherwise the initial check of a piece gets it going.
	completion := storage.NewMapPieceCompletion()
	infoHash := infohash_v2.HashBytes(torrent.infoBytes)
	for i := range st.NumPieces() {
		completion.Set(metainfo.PieceKey{InfoHash: *infoHash.ToShort(), Index: i}, false)
	}
	ci := storage.NewFileWithCompletion(leechCfg.DataDir, completion)
	defer ci.Close()
	leechCfg.DefaultStorage = ci
	leecher, err := NewClient(leechCfg)
	qt.Assert(t, qt.IsNil(err))
	defer leecher.Close()
	lt := torrent.addTo(t, leecher)
	qt.Assert(t, qt.HasLen(lt.AddPieceLayers(torrent.layers), 0))
	lt.AddClientPeer(seeder)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// Like a player that seeks: each reader wants a few pieces only.
	for _, piece := range []int{0, 3, 12, 8, 1} {
		func() {
			r := lt.Files()[0].NewReader()
			defer r.Close()
			r.SetContext(ctx)
			r.SetReadahead(pieceLen)
			_, err := r.Seek(int64(piece*pieceLen), io.SeekStart)
			qt.Assert(t, qt.IsNil(err))
			got := make([]byte, 2*pieceLen)
			_, err = io.ReadFull(r, got)
			qt.Assert(t, qt.IsNil(err), qt.Commentf("at piece %v", piece))
			qt.Check(t, qt.DeepEquals(got, data[piece*pieceLen:][:len(got)]))
		}()
	}
}

func TestAddV2OnlyMetaInfo(t *testing.T) {
	cl := newTestingClient(t)
	torrent := makeV2TestTorrent(t, t.TempDir(), 1<<14, map[string][]byte{"a": {1}})
	_, err := cl.AddTorrent(&metainfo.MetaInfo{InfoBytes: torrent.infoBytes})
	qt.Check(t, qt.ErrorMatches(err, "v2-only torrents .*"))
	_, err = cl.AddMagnet("magnet:?xt=urn:btmh:1220" + strings.Repeat("ab", 32))
	qt.Check(t, qt.ErrorMatches(err, "v2-only torrents .*"))
}

// The padding after files counted as downloaded.
func TestV2BytesCompletedWithoutPadding(t *testing.T) {
	cfg := TestingConfig(t)
	torrent := makeV2TestTorrent(t, cfg.DataDir, 1<<14, map[string][]byte{"a": {1, 2, 3}, "b": {4}})
	qt.Assert(t, qt.IsNil(os.Remove(filepath.Join(cfg.DataDir, "v2", "a"))))
	cl, err := NewClient(cfg)
	qt.Assert(t, qt.IsNil(err))
	defer cl.Close()
	tt := torrent.addTo(t, cl)
	tt.VerifyData()
	qt.Check(t, qt.Equals(tt.BytesCompleted(), 1))
}

// A reader of the whole torrent waited forever for the padding after a file.
func TestTorrentReaderStopsAtV2Padding(t *testing.T) {
	cfg := TestingConfig(t)
	torrent := makeV2TestTorrent(t, cfg.DataDir, 1<<14, map[string][]byte{"a": {1, 2, 3}, "b": {4}})
	cl, err := NewClient(cfg)
	qt.Assert(t, qt.IsNil(err))
	defer cl.Close()
	tt := torrent.addTo(t, cl)
	tt.VerifyData()
	r := tt.NewReader()
	defer r.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r.SetContext(ctx)
	got, err := io.ReadAll(r)
	qt.Check(t, qt.ErrorIs(err, io.ErrUnexpectedEOF))
	qt.Check(t, qt.DeepEquals(got, []byte{1, 2, 3}))
	n, err := r.Read(nil)
	qt.Check(t, qt.IsNil(err))
	qt.Check(t, qt.Equals(n, 0))
}
