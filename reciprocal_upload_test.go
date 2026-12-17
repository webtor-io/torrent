package torrent

import (
	"crypto/rand"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
)

const reciprocalPayloadLen = 1 << 20

// Writes a random payload of 16 KiB pieces to dir and returns it with its metainfo.
func reciprocalPayload(t *testing.T, dir string) ([]byte, *metainfo.MetaInfo) {
	data := make([]byte, reciprocalPayloadLen)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "payload.bin")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	info := metainfo.Info{PieceLength: 16 << 10}
	if err := info.BuildFromFilePath(path); err != nil {
		t.Fatal(err)
	}
	infoBytes, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	return data, &metainfo.MetaInfo{InfoBytes: infoBytes}
}

// Starts a client over dir, adds mi and verifies whatever data dir already holds.
func reciprocalPeer(t *testing.T, dir string, mi *metainfo.MetaInfo, mod func(*ClientConfig)) *Torrent {
	cfg := TestingConfig(t)
	cfg.DataDir = dir
	// One transport, so the peers have one connection.
	cfg.DisableUTP = true
	// TestingConfig's 5 bytes are meant for 2-byte chunks; this payload uses 16 KiB ones.
	cfg.MaxAllocPeerRequestDataPerConn = NewDefaultClientConfig().MaxAllocPeerRequestDataPerConn
	if mod != nil {
		mod(cfg)
	}
	cl, err := NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cl.Close() })
	tor, err := cl.AddTorrent(mi)
	if err != nil {
		t.Fatal(err)
	}
	if err := tor.VerifyData(); err != nil {
		t.Fatal(err)
	}
	return tor
}

// A seeder with all the data and an empty leecher reading it.
func reciprocalSeederAndLeecher(t *testing.T, reciprocalOnly bool) (seeder, leecher *Torrent) {
	dir := t.TempDir()
	_, mi := reciprocalPayload(t, dir)
	seeder = reciprocalPeer(t, dir, mi, func(cfg *ClientConfig) {
		cfg.Seed = true
		cfg.ReciprocalUploadOnly = reciprocalOnly
	})
	leecher = reciprocalPeer(t, t.TempDir(), mi, nil)
	// The reader is not safe to close during a Read, so the reading goroutine owns it; closing
	// the client at cleanup ends the Read.
	r := leecher.NewReader()
	go func() {
		defer r.Close()
		_, _ = io.Copy(io.Discard, r)
	}()
	leecher.AddClientPeer(seeder.cl)
	return
}

// A seeder with ReciprocalUploadOnly gives nothing to a peer that has nothing to give back, yet
// keeps seeding's connection behaviour.
func TestReciprocalUploadOnlyNoFreeUpload(t *testing.T) {
	seeder, leecher := reciprocalSeederAndLeecher(t, true)
	waitFor(t, "an interested leecher on the seeder", func() bool {
		seeder.cl.rLock()
		defer seeder.cl.rUnlock()
		for c := range seeder.conns {
			if c.peerInterested {
				return true
			}
		}
		return false
	})
	time.Sleep(3 * time.Second)
	if n := dataRead(leecher); n != 0 {
		t.Errorf("leecher read %d data bytes from a reciprocal-only seeder, want 0", n)
	}
	seeder.cl.rLock()
	defer seeder.cl.rUnlock()
	if !seeder.seeding() {
		t.Error("seeding() = false, want true: the flag must not change connection behaviour")
	}
	if !seeder.newConnsAllowed() {
		t.Error("newConnsAllowed() = false, want true")
	}
	for c := range seeder.conns {
		if c.peerInterested && !c.useful() {
			t.Error("connection to an interested peer is not useful, so it would not be kept alive")
		}
	}
}

// Without the flag the same seeder uploads unconditionally.
func TestReciprocalUploadOnlyOffSeedsFreely(t *testing.T) {
	_, leecher := reciprocalSeederAndLeecher(t, false)
	select {
	case <-leecher.Complete().On():
	case <-time.After(10 * time.Second):
		t.Fatalf("leecher incomplete after 10s, read %d data bytes",
			dataRead(leecher))
	}
}

// Two peers each hold half the data. A has ReciprocalUploadOnly, B seeds normally but slowly, so A
// gets its half over time and must keep giving back while it does. Both complete only if A still
// uploads under the reciprocity rule.
func TestReciprocalUploadOnlyStillReciprocates(t *testing.T) {
	dirA, dirB := t.TempDir(), t.TempDir()
	data, mi := reciprocalPayload(t, dirA)
	half := len(data) / 2
	zeroed := func(from, to int) []byte {
		b := append([]byte(nil), data...)
		clear(b[from:to])
		return b
	}
	if err := os.WriteFile(filepath.Join(dirA, "payload.bin"), zeroed(half, len(data)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirB, "payload.bin"), zeroed(0, half), 0o644); err != nil {
		t.Fatal(err)
	}
	a := reciprocalPeer(t, dirA, mi, func(cfg *ClientConfig) {
		cfg.Seed = true
		cfg.ReciprocalUploadOnly = true
	})
	b := reciprocalPeer(t, dirB, mi, func(cfg *ClientConfig) {
		cfg.Seed = true
		// 512 KiB at 128 KiB/s: A receives over ~4s and must reciprocate meanwhile.
		cfg.UploadRateLimiter = rate.NewLimiter(128<<10, 16<<10)
	})
	for _, tor := range []*Torrent{a, b} {
		if got := tor.BytesMissing(); got != int64(half) {
			t.Fatalf("%v bytes missing before the exchange, want %v", got, half)
		}
		tor.DownloadAll()
	}
	a.AddClientPeer(b.cl)
	deadline := time.After(30 * time.Second)
	for name, tor := range map[string]*Torrent{"A": a, "B": b} {
		select {
		case <-tor.Complete().On():
		case <-deadline:
			t.Fatalf("%s incomplete after 30s: A read %d, B read %d data bytes", name,
				dataRead(a), dataRead(b))
		}
	}
}

func dataRead(tor *Torrent) int64 {
	s := tor.Stats()
	return s.BytesReadData.Int64()
}
