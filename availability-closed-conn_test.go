package torrent

import (
	"testing"

	"github.com/go-quicktest/qt"

	"github.com/anacrolix/torrent/internal/testutil"
)

// A conn that closed before we got the info, and is still in the Torrent's conns, takes back its
// pieces only once. Counting it when setting the info made dropping the Torrent panic.
func TestInfoIgnoresClosedConnPieces(t *testing.T) {
	tt, c := newNetworkBoundsTestConn(t, TestingConfig(t), false)
	tt.conns[c] = struct{}{}
	qt.Assert(t, qt.IsNil(c.peerSentHave(0)))
	c.close()
	qt.Assert(t, qt.IsNil(tt.setInfoBytesLocked(testutil.GreetingMetaInfo().InfoBytes)))
	tt.deletePeerConn(c)
	tt.assertAllPiecesRelativeAvailabilityZero()
}
