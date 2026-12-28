package torrent

import (
	"testing"
	"time"
)

// Closing a uTP socket under the client lock deadlocked with a peer connecting at that moment, see
// firewallCallback.
func TestCloseReleasesSocketsWithoutClientLock(t *testing.T) {
	cl, err := NewClient(TestingConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	cl.onClose = append(cl.onClose, func() {
		cl.rLock()
		cl.rUnlock()
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		cl.Close()
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Close holds the client lock while it closes the sockets")
	}
}
