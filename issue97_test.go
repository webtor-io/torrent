package torrent

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/anacrolix/torrent/internal/testutil"
	"github.com/anacrolix/torrent/storage"
)

func TestHashPieceAfterStorageClosed(t *testing.T) {
	cl := newTestingClient(t)
	td := t.TempDir()
	cs := storage.NewFile(td)
	defer cs.Close()
	mi := testutil.GreetingMetaInfo()
	tt := cl.newTorrent(mi.HashInfoBytes(), cs)
	require.NoError(t, tt.SetInfoBytes(mi.InfoBytes))
	go tt.piece(0).VerifyDataContext(t.Context())
	require.NoError(t, tt.storage.Close())
}
