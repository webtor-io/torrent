//go:build go1.25

package torrent

import (
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-quicktest/qt"
)

// While the write buffer is full we don't read, so the read deadline can't end the conn of a peer
// that neither reads nor sends.
func TestReadLoopWaitTimesOut(t *testing.T) {
	cl := newTestingClient(t)
	tt := cl.newTorrentForTesting()
	synctest.Test(t, func(t *testing.T) {
		ours, theirs := net.Pipe()
		defer ours.Close()
		defer theirs.Close()
		c := cl.newConnection(ours, newConnectionOpts{network: "test"})
		c.setTorrent(tt)
		c.initMessageWriter()
		c.messageWriter.writeBuffer.Write(make([]byte, maxReadLoopWriteBufferLen+1))
		start := time.Now()
		cl.lock()
		defer cl.unlock()
		qt.Check(t, qt.ErrorMatches(c.mainReadLoop(), "timed out waiting for the peer to read"))
		qt.Check(t, qt.Equals(time.Since(start), peerReadTimeout))
	})
}
