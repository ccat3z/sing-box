package cloudflarebest

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/sagernet/sing-box/adapter/outbound"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	cfbest "github.com/sagernet/sing-box/service/cloudflarebest"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/service"

	"github.com/stretchr/testify/require"
)

var (
	site443  = M.ParseSocksaddrHostPort("example.com", 443)
	site80   = M.ParseSocksaddrHostPort("example.com", 80)
	site6443 = M.ParseSocksaddrHostPort("2606:4700::1", 443)
)

// The dialer and logger helpers live in the service package's tests, which
// cannot be imported from here; these are the ones the outbound tests need.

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

func (d *fakeDialer) packetDestinations() []M.Socksaddr {
	d.access.Lock()
	defer d.access.Unlock()
	return append([]M.Socksaddr(nil), d.packets...)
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

var (
	testBest = netip.MustParseAddr("104.16.0.1")
	pipeDial = func(context.Context, M.Socksaddr) (net.Conn, error) {
		client, _ := net.Pipe()
		return client, nil
	}
)

func failedDial(context.Context, M.Socksaddr) (net.Conn, error) {
	return nil, errors.New("unreachable")
}

// newTestOutbound builds the outbound on a real tester of its own, the way it
// is built on the service's.
func newTestOutbound(t *testing.T, dialer *fakeDialer) *Outbound {
	t.Helper()
	options, _, err := cfbest.NewTesterOptions(&option.CloudflareBestServiceOptions{
		Threads:          4,
		PingTimes:        2,
		DownloadDisabled: true,
		DownloadCount:    2,
	})
	require.NoError(t, err)
	tester := cfbest.NewTester(context.Background(), log.NewNOPFactory().Logger(), dialer, options,
		[]netip.Prefix{netip.MustParsePrefix("104.16.0.0/24")}, nil)
	t.Cleanup(func() {
		require.NoError(t, tester.Close())
	})
	return &Outbound{
		Adapter: outbound.NewAdapter(C.TypeCloudflareBest, "cf-best", []string{N.NetworkTCP, N.NetworkUDP}, nil),
		logger:  log.NewNOPFactory().Logger(),
		dialer:  dialer,
		tester:  tester,
	}
}

func selectBest(t *testing.T, o *Outbound) *cfbest.Selection {
	t.Helper()
	sel := &cfbest.Selection{Addr: testBest, Delay: 42 * time.Millisecond}
	o.tester.SetBest(sel)
	return sel
}

func TestNewOutboundRequiresService(t *testing.T) {
	// Services are built before outbounds and publish themselves on the context.
	_, err := NewOutbound(service.ContextWithDefaultRegistry(context.Background()), nil, log.NewNOPFactory().Logger(), "cf-best", option.CloudflareBestOutboundOptions{})
	require.ErrorContains(t, err, "requires a cloudflare-best service")
}

func TestOutboundRewriteRules(t *testing.T) {
	dialer := &fakeDialer{}
	o := newTestOutbound(t, dialer)

	// No selection yet: the original destination, exactly like direct.
	_, err := o.DialContext(context.Background(), "tcp", site443)
	require.NoError(t, err)
	require.Equal(t, []M.Socksaddr{site443}, dialer.destinations())

	selectBest(t, o)
	for _, test := range []struct {
		name        string
		network     string
		destination M.Socksaddr
		viaBest     bool
	}{
		{"domain on 443", "tcp", site443, true},
		{"ipv6 on 443", "tcp", site6443, true},
		{"ip on 443", "tcp", M.ParseSocksaddrHostPort("162.158.1.1", 443), true},
		{"port 80", "tcp", site80, false},
		{"udp", "udp", site443, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			dialer.access.Lock()
			dialer.dialed = nil
			dialer.access.Unlock()
			conn, err := o.DialContext(context.Background(), test.network, test.destination)
			require.NoError(t, err)
			require.NoError(t, conn.Close())
			if test.viaBest {
				require.Equal(t, []M.Socksaddr{M.SocksaddrFrom(testBest, 443)}, dialer.destinations())
			} else {
				require.Equal(t, []M.Socksaddr{test.destination}, dialer.destinations())
			}
		})
	}
}

func TestOutboundParallelDial(t *testing.T) {
	dialer := &fakeDialer{}
	o := newTestOutbound(t, dialer)
	addresses := []netip.Addr{netip.MustParseAddr("104.16.1.1"), netip.MustParseAddr("2606:4700::1")}
	destination := M.SocksaddrFrom(addresses[0], 443)

	conn, err := o.DialParallelNetwork(context.Background(), "tcp", destination, addresses, nil, nil, nil, 0)
	require.NoError(t, err)
	require.NoError(t, conn.Close())
	require.Equal(t, []M.Socksaddr{destination}, dialer.destinations(), "without a selection the first address is dialed")

	selectBest(t, o)
	conn, err = o.DialParallelNetwork(context.Background(), "tcp", destination, addresses, nil, nil, nil, 0)
	require.NoError(t, err)
	require.NoError(t, conn.Close())
	require.Equal(t, []M.Socksaddr{destination, M.SocksaddrFrom(testBest, 443)}, dialer.destinations())

	conn, err = o.DialParallel(context.Background(), "tcp", M.SocksaddrFrom(addresses[0], 80), addresses)
	require.NoError(t, err)
	require.NoError(t, conn.Close())
	require.Len(t, dialer.destinations(), 3)
}

func TestOutboundPacketConnectionsAreNotRewritten(t *testing.T) {
	dialer := &fakeDialer{}
	o := newTestOutbound(t, dialer)
	selectBest(t, o)

	siteIP443 := M.ParseSocksaddrHostPort("162.158.1.1", 443)
	_, _ = o.ListenPacket(context.Background(), site443)
	_, _, _ = o.ListenSerialNetworkPacket(context.Background(), siteIP443, nil, nil, nil, nil, 0)
	require.Equal(t, []M.Socksaddr{site443, siteIP443}, dialer.packetDestinations())
	require.Empty(t, dialer.destinations())
}

func TestOutboundBestDialFailure(t *testing.T) {
	dialer := &fakeDialer{dial: func(_ context.Context, destination M.Socksaddr) (net.Conn, error) {
		if destination.Addr == testBest {
			return nil, errors.New("unreachable")
		}
		return pipeDial(context.Background(), destination)
	}}
	o := newTestOutbound(t, dialer)
	sel := selectBest(t, o)

	// While the best IP fails, every connection falls back to the original destination.
	for range cfbest.MaxConsecutiveFailures {
		conn, err := o.DialContext(context.Background(), "tcp", site443)
		require.NoError(t, err)
		require.NoError(t, conn.Close())
	}
	require.Len(t, dialer.destinations(), 2*cfbest.MaxConsecutiveFailures)
	require.Nil(t, o.tester.Best(), "the best IP is dropped after cfbest.MaxConsecutiveFailures")

	// Dropped: the next connection goes straight to the original destination.
	conn, err := o.DialContext(context.Background(), "tcp", site443)
	require.NoError(t, err)
	require.NoError(t, conn.Close())
	require.Len(t, dialer.destinations(), 2*cfbest.MaxConsecutiveFailures+1)

	// Failures are counted per selection: a stale selection cannot drop a new one.
	o.tester.SetBest(&cfbest.Selection{Addr: netip.MustParseAddr("104.16.0.9")})
	for range cfbest.MaxConsecutiveFailures {
		o.tester.RecordFailure(sel)
	}
	require.NotNil(t, o.tester.Best())
}

func TestOutboundBestDialSuccessResetsFailures(t *testing.T) {
	dialer := &fakeDialer{}
	var fail bool
	dialer.dial = func(_ context.Context, destination M.Socksaddr) (net.Conn, error) {
		if destination.Addr == testBest && fail {
			return nil, errors.New("unreachable")
		}
		return pipeDial(context.Background(), destination)
	}
	o := newTestOutbound(t, dialer)
	selectBest(t, o)

	for range 2 {
		for range cfbest.MaxConsecutiveFailures - 1 {
			fail = true
			_, err := o.DialContext(context.Background(), "tcp", site443)
			require.NoError(t, err)
		}
		fail = false
		conn, err := o.DialContext(context.Background(), "tcp", site443)
		require.NoError(t, err)
		require.NoError(t, conn.Close())
	}
	require.NotNil(t, o.tester.Best(), "a success in between keeps the best IP")
}

func TestOutboundCancelledDialIsNotAFailure(t *testing.T) {
	dialer := &fakeDialer{dial: func(ctx context.Context, _ M.Socksaddr) (net.Conn, error) {
		return nil, ctx.Err()
	}}
	o := newTestOutbound(t, dialer)
	selectBest(t, o)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := o.DialContext(ctx, "tcp", site443)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, []M.Socksaddr{M.SocksaddrFrom(testBest, 443)}, dialer.destinations(), "no fallback is attempted for a client that went away")
	require.NotNil(t, o.tester.Best())
	require.Zero(t, o.tester.Best().Failures())
}
