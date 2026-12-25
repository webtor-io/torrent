package torrent

import (
	"net"
	"net/netip"
	"testing"

	qt "github.com/go-quicktest/qt"
)

// A ban applies to both the 4 and 16 byte forms of an IPv4 address, whichever was banned. Outgoing
// dials and new peers are checked with the latter.
func TestBanPeerIPv4(t *testing.T) {
	ip4 := net.IPv4(192, 0, 2, 1).To4()
	for _, banned := range []net.IP{ip4, ip4.To16()} {
		cl := newTestingClient(t)
		tor := cl.newTorrentForTesting()
		cl.lock()
		cl.banPeerIP(banned)
		for _, addr := range []PeerRemoteAddr{
			netip.MustParseAddrPort("192.0.2.1:6881"),
			netip.MustParseAddrPort("[::ffff:192.0.2.1]:6881"),
			&net.TCPAddr{IP: ip4, Port: 6881},
			&net.TCPAddr{IP: ip4.To16(), Port: 6881},
		} {
			qt.Check(t, qt.IsTrue(cl.badPeerAddr(addr)))
			qt.Check(t, qt.IsFalse(tor.addPeer(PeerInfo{Addr: addr})))
		}
		qt.Check(t, qt.IsTrue(cl.badPeerIPPort(ip4, 6881)))
		qt.Check(t, qt.IsTrue(cl.badPeerIPPort(ip4.To16(), 6881)))
		qt.Check(t, qt.IsFalse(cl.badPeerIPPort(net.IPv4(192, 0, 2, 2), 6881)))
		qt.Check(t, qt.DeepEquals(cl.badPeerIPsLocked(), []string{"192.0.2.1"}))
		cl.unlock()
	}
}

// A peer whose address has no IP can't be banned.
func TestBanPeerNoIp(t *testing.T) {
	cl := newTestingClient(t)
	cl.lock()
	defer cl.unlock()
	cl.banPeerIP(nil)
	qt.Check(t, qt.HasLen(cl.badPeerIPs, 0))
}
