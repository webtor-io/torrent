package torrent

import (
	"bytes"
	"context"
	"io"
	"net"
	"runtime"
	"runtime/pprof"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/internal/testutil"
	pp "github.com/anacrolix/torrent/peer_protocol"
)

// A peer that repeats its extended handshake must not leave PEX timer goroutines blocked after the
// conn is gone: each one holds the conn, and so the Torrent and the Client.
func TestRepeatedExtendedHandshakeDoesNotLeak(t *testing.T) {
	const repeats = 100
	ih := testutil.GreetingMetaInfo().HashInfoBytes()

	l, err := net.Listen("tcp4", "127.0.0.1:0")
	require.NoError(t, err)
	defer l.Close()
	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, err = pp.Handshake(
			context.Background(), conn, &ih, [20]byte{1}, pp.NewPeerExtensionBytes(pp.ExtensionBitLtep, pp.ExtensionBitFast))
		if err != nil {
			return
		}
		msg := pp.Message{
			Type:       pp.Extended,
			ExtendedID: pp.HandshakeExtendedID,
			ExtendedPayload: bencode.MustMarshal(pp.ExtendedHandshakeMessage{
				M: map[pp.ExtensionName]pp.ExtensionNumber{pp.ExtensionNamePex: 1},
			}),
		}.MustMarshalBinary()
		conn.Write(bytes.Repeat(msg, repeats))
		io.Copy(io.Discard, conn)
	}()

	cfg := TestingConfig(t)
	cfg.DisableUTP = true
	cfg.HeaderObfuscationPolicy = HeaderObfuscationPolicy{RequirePreferred: true}
	handshakes := make(chan struct{}, repeats)
	cfg.Callbacks.ReadExtendedHandshake = func(*PeerConn, *pp.ExtendedHandshakeMessage) {
		handshakes <- struct{}{}
	}
	cl, err := NewClient(cfg)
	require.NoError(t, err)
	collected := make(chan struct{})
	runtime.AddCleanup(cl, func(c chan struct{}) { close(c) }, collected)
	tt, _ := cl.AddTorrentInfoHash(ih)
	tt.AddPeers([]PeerInfo{{Addr: l.Addr(), Trusted: true}})
	for range repeats {
		select {
		case <-handshakes:
		case <-time.After(10 * time.Second):
			t.Fatal("peer's handshakes not received")
		}
	}
	// The callback runs before the handshake is processed, with the client locked.
	cl.lock()
	listed := tt.pex.nc
	cl.unlock()
	require.Equal(t, 1, listed, "conns listed for PEX")
	cl.Close()
	cl, tt = nil, nil

	clientCollected := false
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		runtime.GC()
		select {
		case <-collected:
			clientCollected = true
		default:
		}
		if clientCollected && pexTimerGoroutines() == 0 {
			return
		}
	}
	t.Fatalf("after Close: %d PEX timer goroutines left, client collected: %v",
		pexTimerGoroutines(), clientCollected)
}

func pexTimerGoroutines() int {
	var b bytes.Buffer
	pprof.Lookup("goroutine").WriteTo(&b, 2)
	return strings.Count(b.String(), "torrent.(*pexConnState).Init.func1(")
}
