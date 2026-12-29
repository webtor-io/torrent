package torrent

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	g "github.com/anacrolix/generics"
	"github.com/go-quicktest/qt"
	"github.com/stretchr/testify/require"

	"github.com/anacrolix/torrent/internal/testutil"
	"github.com/anacrolix/torrent/metainfo"
)

func TestReaderReadContext(t *testing.T) {
	cl, err := NewClient(TestingConfig(t))
	require.NoError(t, err)
	defer cl.Close()
	tt, err := cl.AddTorrent(testutil.GreetingMetaInfo())
	require.NoError(t, err)
	defer tt.Drop()
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(time.Millisecond))
	defer cancel()
	r := tt.Files()[0].NewReader()
	defer r.Close()
	_, err = r.ReadContext(ctx, make([]byte, 1))
	require.EqualValues(t, context.DeadlineExceeded, err)
}

func TestReaderSetContextAndRead(t *testing.T) {
	cl, err := NewClient(TestingConfig(t))
	require.NoError(t, err)
	defer cl.Close()
	tt, err := cl.AddTorrent(testutil.GreetingMetaInfo())
	require.NoError(t, err)
	defer tt.Drop()
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(time.Millisecond))
	defer cancel()
	r := tt.Files()[0].NewReader()
	defer r.Close()
	r.SetContext(ctx)
	_, err = r.Read(make([]byte, 1))
	require.EqualValues(t, context.DeadlineExceeded, err)
}

type recordingHandler struct {
	mu   sync.Mutex
	msgs []string
}

func (h *recordingHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *recordingHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	h.msgs = append(h.msgs, r.Message)
	h.mu.Unlock()
	return nil
}
func (h *recordingHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *recordingHandler) WithGroup(string) slog.Handler      { return h }

// A read abandoned by its caller returns the context error and does not go
// through the storage-failure recovery (reset, completion resync, retry), which
// logged three errors per abandoned read.
func TestReaderCancelledReadIsNotAStorageFailure(t *testing.T) {
	cfg := TestingConfig(t)
	h := &recordingHandler{}
	cfg.Slogger = slog.New(h)
	cl, err := NewClient(cfg)
	require.NoError(t, err)
	defer cl.Close()
	tt, err := cl.AddTorrent(testutil.GreetingMetaInfo())
	require.NoError(t, err)
	defer tt.Drop()
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(time.Millisecond))
	defer cancel()
	r := tt.Files()[0].NewReader()
	defer r.Close()
	r.SetContext(ctx)
	_, err = r.Read(make([]byte, 1))
	require.EqualValues(t, context.DeadlineExceeded, err)
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, m := range h.msgs {
		switch m {
		case "initial read failed", "read failed after reader reset", "read failed after completion resync":
			t.Fatalf("cancelled read went through storage-failure recovery: %q", m)
		}
	}
}

// Closing a reader only updates the pieces it covered. The result must be the same as updating all
// of them.
func TestReaderCloseUpdatesPiecePriorities(t *testing.T) {
	cl := newTestingClient(t)
	const pieceLength = 1 << 14
	tt := cl.newTorrentForTesting()
	tt.initialPieceCheckDisabled = true
	qt.Assert(t, qt.IsNil(tt.setInfoUnlocked(&metainfo.Info{
		Name:        "x",
		PieceLength: pieceLength,
		Length:      100 * pieceLength,
		Pieces:      make([]byte, 100*metainfo.HashSize),
	})))
	cl.lock()
	for i := range tt.numPieces() {
		tt.setPieceCompletion(i, g.Some(false))
	}
	cl.unlock()
	newReader := func(piece int64) Reader {
		r := tt.NewReader().(*reader)
		r.SetReadahead(10 * pieceLength)
		cl.lock()
		defer cl.unlock()
		// As while a Read waits for data.
		r.reading = true
		r.pos = piece * pieceLength
		r.posChanged()
		return r
	}
	readers := []Reader{newReader(10), newReader(15), newReader(60)}
	qt.Assert(t, qt.Equals(tt._pendingPieces.GetCardinality(), 25))
	for _, r := range readers {
		qt.Assert(t, qt.IsNil(r.Close()))
		cl.lock()
		got := tt._pendingPieces.Clone()
		tt.updateAllPiecePriorities("test")
		qt.Check(t, qt.IsTrue(got.Equals(&tt._pendingPieces)))
		cl.unlock()
	}
	qt.Check(t, qt.IsTrue(tt._pendingPieces.IsEmpty()))
}
