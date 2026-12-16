package cloudflarebest

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync"
	"testing"
	"time"

	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/log"
	M "github.com/sagernet/sing/common/metadata"

	"github.com/stretchr/testify/require"
)

var (
	testBest  = netip.MustParseAddr("104.16.0.1")
	testLossy = netip.MustParseAddr("104.16.0.2")
	testDead  = netip.MustParseAddr("104.16.0.3")
)

// fakeDialer records every dial and leaves the result to dial, which returns a
// pipe when nil.
type fakeDialer struct {
	access  sync.Mutex
	dialed  []M.Socksaddr
	dial    func(ctx context.Context, destination M.Socksaddr) (net.Conn, error)
	packets []M.Socksaddr
}

func (d *fakeDialer) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	d.access.Lock()
	d.dialed = append(d.dialed, destination)
	dial := d.dial
	d.access.Unlock()
	if dial != nil {
		return dial(ctx, destination)
	}
	client, _ := net.Pipe()
	return client, nil
}

func (d *fakeDialer) ListenPacket(_ context.Context, destination M.Socksaddr) (net.PacketConn, error) {
	d.access.Lock()
	defer d.access.Unlock()
	d.packets = append(d.packets, destination)
	return nil, errors.New("not implemented")
}

func (d *fakeDialer) DialParallelInterface(ctx context.Context, network string, destination M.Socksaddr, _ *C.NetworkStrategy, _ []C.InterfaceType, _ []C.InterfaceType, _ time.Duration) (net.Conn, error) {
	return d.DialContext(ctx, network, destination)
}

func (d *fakeDialer) ListenSerialInterfacePacket(ctx context.Context, destination M.Socksaddr, _ *C.NetworkStrategy, _ []C.InterfaceType, _ []C.InterfaceType, _ time.Duration) (net.PacketConn, error) {
	return d.ListenPacket(ctx, destination)
}

func (d *fakeDialer) destinations() []M.Socksaddr {
	d.access.Lock()
	defer d.access.Unlock()
	return append([]M.Socksaddr(nil), d.dialed...)
}

func (d *fakeDialer) dialCount() int {
	d.access.Lock()
	defer d.access.Unlock()
	return len(d.dialed)
}

func (d *fakeDialer) packetDestinations() []M.Socksaddr {
	d.access.Lock()
	defer d.access.Unlock()
	return append([]M.Socksaddr(nil), d.packets...)
}

func pipeDial(context.Context, M.Socksaddr) (net.Conn, error) {
	client, _ := net.Pipe()
	return client, nil
}

func failedDial(context.Context, M.Socksaddr) (net.Conn, error) {
	return nil, errors.New("unreachable")
}

// newTestTLSServer starts an HTTPS test server whose certificate the returned
// dialer and root pool trust. The dialer sends every candidate to the server.
func newTestTLSServer(t *testing.T, handler http.HandlerFunc) (dial func(context.Context, M.Socksaddr) (net.Conn, error), tlsConfig *tls.Config) {
	t.Helper()
	server := httptest.NewUnstartedServer(handler)
	server.StartTLS()
	t.Cleanup(server.Close)
	var netDialer net.Dialer
	return func(ctx context.Context, _ M.Socksaddr) (net.Conn, error) {
		return netDialer.DialContext(ctx, "tcp", server.Listener.Addr().String())
	}, server.Client().Transport.(*http.Transport).TLSClientConfig
}

func testLogger() log.ContextLogger {
	return log.NewNOPFactory().Logger()
}

func testTesterOptions() TesterOptions {
	return TesterOptions{
		threads:          4,
		pingTimes:        2,
		maxLossRate:      1,
		downloadDisabled: true,
		downloadCount:    2,
		interval:         time.Hour,
		idleTimeout:      time.Hour,
		retestGap:        time.Minute,
	}
}

func mustPrefixes(t *testing.T, lines ...string) []netip.Prefix {
	t.Helper()
	prefixes, err := parseRanges(lines)
	require.NoError(t, err)
	return prefixes
}

func bestOf(t *testing.T, tester *Tester) *Selection {
	t.Helper()
	require.Eventually(t, func() bool {
		return tester.Best() != nil
	}, 5*time.Second, 10*time.Millisecond)
	return tester.Best()
}
