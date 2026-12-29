package torrent

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-quicktest/qt"

	"github.com/anacrolix/torrent/internal/testutil"
)

type failingDhtServer struct {
	DhtServer
	announces atomic.Int32
}

func (me *failingDhtServer) Announce([20]byte, int, bool) (DhtAnnounce, error) {
	me.announces.Add(1)
	return nil, errors.New("no bootstrap nodes")
}

// Announcing fails at once when the bootstrap nodes can't be looked up. It used to be retried
// without a pause, and the pause mustn't outlive the Torrent.
func TestDhtAnnounceErrorPauses(t *testing.T) {
	cl := newTestingClient(t)
	tt, _ := cl.AddTorrentInfoHash(testutil.GreetingMetaInfo().HashInfoBytes())
	cl.lock()
	// The announcer only runs if we can connect to peers.
	cl.dialers = append(cl.dialers, NetworkDialer{Network: "tcp"})
	cl.unlock()
	var ds failingDhtServer
	done := make(chan struct{})
	go func() {
		defer close(done)
		tt.dhtAnnouncer(&ds)
	}()
	time.Sleep(200 * time.Millisecond)
	qt.Check(t, qt.Equals(ds.announces.Load(), 1))
	tt.Drop()
	select {
	case <-done:
	case <-time.After(dhtAnnounceErrorDelay / 2):
		t.Fatal("announcer still waiting after the torrent was dropped")
	}
}
