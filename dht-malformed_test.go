package torrent

import (
	"net"
	"strings"
	"testing"
	"time"

	"github.com/anacrolix/dht/v2"
	"github.com/go-quicktest/qt"
)

// Packets that anyone can send mustn't crash us, whether they are queries or not.
func TestDhtMalformedMessages(t *testing.T) {
	cfg := TestingConfig(t)
	cfg.NoDHT = false
	cfg.DisableIPv6 = true
	cfg.DhtStartingNodes = func(string) dht.StartingNodesGetter {
		return func() ([]dht.Addr, error) { return nil, nil }
	}
	cl, err := NewClient(cfg)
	qt.Assert(t, qt.IsNil(err))
	defer cl.Close()
	c, err := net.Dial("udp", cl.DhtServers()[0].Addr().String())
	qt.Assert(t, qt.IsNil(err))
	defer c.Close()
	id := "2:id20:" + strings.Repeat("a", 20)
	for _, packet := range []string{
		"d1:q13:announce_peer1:t1:x1:y1:qe",
		"d1:q3:put1:t1:x1:y1:qe",
		"d1:q3:get1:t1:x1:y1:qe",
		"d1:q9:get_peers1:t1:x1:y1:qe",
		"d1:q9:find_node1:t1:x1:y1:qe",
		"d2:ip1:a1:t1:x1:y1:re",
		"d2:ip0:1:t1:x1:y1:qe",
		"d1:rd" + id + "6:valuesl1:aee1:t1:x1:y1:re",
		"d1:t1:x1:y1:re",
		"d1:ele1:t1:x1:y1:ee",
	} {
		_, err := c.Write([]byte(packet))
		qt.Assert(t, qt.IsNil(err))
	}
	// It still answers.
	c.Write([]byte("d1:ad" + id + "e1:q4:ping1:t4:last1:y1:qe"))
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	b := make([]byte, 1500)
	for {
		n, err := c.Read(b)
		qt.Assert(t, qt.IsNil(err))
		if strings.Contains(string(b[:n]), "4:last") {
			return
		}
	}
}
