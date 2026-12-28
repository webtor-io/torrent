package udp

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/go-quicktest/qt"
)

type repeatingTracker struct {
	d      *Dispatcher
	copies int
}

// Answers each request with an error response, several times over.
func (me repeatingTracker) Write(b []byte) (int, error) {
	var h RequestHeader
	if err := Read(bytes.NewReader(b), &h); err != nil {
		return 0, err
	}
	var resp bytes.Buffer
	if err := Write(&resp, ResponseHeader{Action: ActionError, TransactionId: h.TransactionId}); err != nil {
		return 0, err
	}
	// Like the socket's read loop.
	go func() {
		for range me.copies {
			me.d.Dispatch(resp.Bytes(), nil)
		}
	}()
	return len(b), nil
}

// The third copy of a response used to block the read loop with the dispatcher locked, and with it
// the request it was for.
func TestRepeatedResponses(t *testing.T) {
	var d Dispatcher
	cl := Client{Dispatcher: &d, Writer: repeatingTracker{&d, 30}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 100 {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			cl.Announce(ctx, AnnounceRequest{}, Options{}, nil)
			cancel()
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("announce didn't return")
	}
	qt.Check(t, qt.HasLen(d.transactions, 0))
}
