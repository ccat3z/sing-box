package cloudflarebest

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sagernet/sing-box/adapter"
	boxOutbound "github.com/sagernet/sing-box/adapter/outbound"
	boxService "github.com/sagernet/sing-box/adapter/service"
	"github.com/sagernet/sing-box/common/dialer"
	"github.com/sagernet/sing-box/experimental/cachefile"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common/json/badoption"
	"github.com/sagernet/sing/common/logger"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/service"
	"github.com/sagernet/sing/service/filemanager"

	"github.com/stretchr/testify/require"
)

// fakeOutbound is the outbound a test sends the probes through.
type fakeOutbound struct {
	boxOutbound.Adapter
	dial func(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error)
}

func (o *fakeOutbound) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	return o.dial(ctx, network, destination)
}

func (o *fakeOutbound) ListenPacket(context.Context, M.Socksaddr) (net.PacketConn, error) {
	return nil, errors.New("not implemented")
}

// fakeSpeedTestOutbound is a cloudflare-best outbound: not something the
// speed test may measure through.
type fakeSpeedTestOutbound struct {
	fakeOutbound
}

func (o *fakeSpeedTestOutbound) Status() adapter.CloudflareBestStatus {
	return adapter.CloudflareBestStatus{}
}
func (o *fakeSpeedTestOutbound) Refresh() bool { return false }
func (o *fakeSpeedTestOutbound) Stop() bool    { return false }

// recordingOutbound notes every dial it is asked for.
type recordingOutbound struct {
	fakeOutbound
	access sync.Mutex
	dials  []M.Socksaddr
}

func newRecordingOutbound(tag string) *recordingOutbound {
	outbound := &recordingOutbound{}
	outbound.Adapter = boxOutbound.NewAdapter("direct", tag, nil, nil)
	outbound.dial = func(_ context.Context, _ string, destination M.Socksaddr) (net.Conn, error) {
		outbound.access.Lock()
		outbound.dials = append(outbound.dials, destination)
		outbound.access.Unlock()
		return pipeDial(context.Background(), destination)
	}
	return outbound
}

func (o *recordingOutbound) dialCount() int {
	o.access.Lock()
	defer o.access.Unlock()
	return len(o.dials)
}

func (o *recordingOutbound) dialed() []M.Socksaddr {
	o.access.Lock()
	defer o.access.Unlock()
	return append([]M.Socksaddr(nil), o.dials...)
}

// emptyDirectOutbound is a `direct` outbound without any dial field, which a
// detour refuses everywhere in sing-box.
type emptyDirectOutbound struct {
	*recordingOutbound
}

func (o *emptyDirectOutbound) IsEmpty() bool { return true }

// lazyConn is what an outbound that only connects on the first write returns.
type lazyConn struct {
	net.Conn
	writes atomic.Int32
}

func (c *lazyConn) NeedHandshakeForWrite() bool { return true }

func (c *lazyConn) Write(b []byte) (int, error) {
	c.writes.Add(1)
	return len(b), nil
}

type fakeOutboundManager struct {
	adapter.OutboundManager
	outbounds map[string]adapter.Outbound
}

func (m *fakeOutboundManager) Outbound(tag string) (adapter.Outbound, bool) {
	outbound, loaded := m.outbounds[tag]
	return outbound, loaded
}

// registerOutbounds gives ctx the outbounds a detour can name.
func registerOutbounds(ctx context.Context, outbounds map[string]adapter.Outbound) context.Context {
	service.MustRegister[adapter.OutboundManager](ctx, &fakeOutboundManager{outbounds: outbounds})
	return ctx
}

func testServiceOptions(detour string) option.CloudflareBestServiceOptions {
	return option.CloudflareBestServiceOptions{
		Threads:          4,
		PingTimes:        2,
		DownloadDisabled: true,
		DownloadCount:    2,
		Ranges:           badoption.Listable[string]{"104.16.0.0/24"},
		DialerOptions:    option.DialerOptions{Detour: detour},
	}
}

// newTestService builds the service on a tester with the given dialer, as a
// service without a detour.
func newTestService(t *testing.T, ctx context.Context, dialer N.Dialer) *Service {
	t.Helper()
	serviceOptions := testServiceOptions("")
	options, prefixes, err := NewTesterOptions(&serviceOptions)
	require.NoError(t, err)
	newService := &Service{
		Adapter: boxService.NewAdapter("cloudflare-best", "cf"),
		ctx:     ctx,
		tester:  NewTester(ctx, log.NewNOPFactory().Logger(), dialer, options, prefixes, nil, nil),
	}
	t.Cleanup(func() {
		newService.Close()
	})
	return newService
}

// newTestDetourService builds the service through NewService, detouring to "probe".
func newTestDetourService(t *testing.T, ctx context.Context) *Service {
	t.Helper()
	created, err := NewService(ctx, log.NewNOPFactory().Logger(), "0", testServiceOptions("probe"))
	require.NoError(t, err)
	t.Cleanup(func() { created.Close() })
	return created.(*Service)
}

// testDetourDialer is the probe dialer NewService builds for a detour.
func testDetourDialer(t *testing.T, ctx context.Context, detour string) N.Dialer {
	t.Helper()
	probeDialer, err := dialer.NewWithOptions(dialer.Options{
		Context:        ctx,
		Options:        option.DialerOptions{Detour: detour},
		RemoteIsDomain: true,
		DirectOutbound: true,
	})
	require.NoError(t, err)
	return probeDialer
}

func TestNewService(t *testing.T) {
	t.Run("a second service is refused before it replaces the first", func(t *testing.T) {
		ctx := registerOutbounds(service.ContextWithDefaultRegistry(context.Background()), map[string]adapter.Outbound{"probe": newRecordingOutbound("probe")})
		first, err := NewService(ctx, log.NewNOPFactory().Logger(), "0", testServiceOptions("probe"))
		require.NoError(t, err)
		t.Cleanup(func() { first.Close() })

		second, err := NewService(ctx, log.NewNOPFactory().Logger(), "1", testServiceOptions("probe"))
		require.ErrorContains(t, err, "multiple cloudflare-best services are not supported")
		require.Nil(t, second)
		require.Same(t, first.(*Service), service.FromContext[*Service](ctx), "outbounds still find the first one")
	})

	t.Run("tcp_fast_open is refused", func(t *testing.T) {
		ctx := registerOutbounds(service.ContextWithDefaultRegistry(context.Background()), map[string]adapter.Outbound{"probe": newRecordingOutbound("probe")})
		serviceOptions := testServiceOptions("probe")
		serviceOptions.TCPFastOpen = true
		created, err := NewService(ctx, log.NewNOPFactory().Logger(), "0", serviceOptions)
		require.ErrorContains(t, err, "`tcp_fast_open` is not supported")
		require.Nil(t, created)
	})

	t.Run("a detour needs an outbound manager", func(t *testing.T) {
		created, err := NewService(service.ContextWithDefaultRegistry(context.Background()), log.NewNOPFactory().Logger(), "0", testServiceOptions("probe"))
		require.ErrorContains(t, err, "missing outbound manager")
		require.Nil(t, created)
	})
}

// fakeNetworkManager is the network manager as NewService sees it: it asks for
// the Wi-Fi state, and with a detour nothing else is asked of it.
type fakeNetworkManager struct {
	adapter.NetworkManager
	required bool
}

func (m *fakeNetworkManager) RequireWIFIState() { m.required = true }

func TestNewServiceRequiresWIFIState(t *testing.T) {
	ctx := registerOutbounds(service.ContextWithDefaultRegistry(context.Background()), map[string]adapter.Outbound{"probe": newRecordingOutbound("probe")})
	network := &fakeNetworkManager{}
	service.MustRegister[adapter.NetworkManager](ctx, network)

	created, err := NewService(ctx, log.NewNOPFactory().Logger(), "0", testServiceOptions("probe"))
	require.NoError(t, err)
	t.Cleanup(func() { created.Close() })
	require.True(t, network.required, "the best IP is kept per Wi-Fi, which takes the Wi-Fi state")
	require.Same(t, network, created.(*Service).tester.network)
}

func TestServiceDetour(t *testing.T) {
	t.Run("the first round goes through it, once the outbounds are started", func(t *testing.T) {
		probeOutbound := newRecordingOutbound("probe")
		newService := newTestDetourService(t, registerOutbounds(service.ContextWithDefaultRegistry(context.Background()), map[string]adapter.Outbound{"probe": probeOutbound}))

		require.NoError(t, newService.Start(adapter.StartStateInitialize))
		require.NoError(t, newService.Start(adapter.StartStateStart))
		require.Zero(t, probeOutbound.dialCount(), "no probe before the last stage")

		require.NoError(t, newService.Start(adapter.StartStateStarted))
		require.Eventually(t, func() bool { return probeOutbound.dialCount() >= 2 }, 5*time.Second, 10*time.Millisecond)
		// The last ping and the publication of its result are separate steps.
		require.Eventually(t, func() bool { return newService.Tester().Best() != nil }, 5*time.Second, 10*time.Millisecond)
	})

	t.Run("the probes are its connections", func(t *testing.T) {
		probeOutbound := newRecordingOutbound("probe")
		ctx := registerOutbounds(service.ContextWithDefaultRegistry(context.Background()), map[string]adapter.Outbound{"probe": probeOutbound})
		result := pingAddr(context.Background(), testDetourDialer(t, ctx, "probe"), netip.MustParseAddr("104.16.0.7"), latencyOptions{threads: 1, pingTimes: 2, maxLossRate: 1})
		require.Equal(t, 2, result.received)
		require.Equal(t, []M.Socksaddr{
			M.ParseSocksaddrHostPort("104.16.0.7", 443),
			M.ParseSocksaddrHostPort("104.16.0.7", 443),
		}, probeOutbound.dialed())
	})

	// The start is where sing-box checks a dialer's detour, as for the DNS
	// transports: the errors are its own.
	for _, test := range []struct {
		name      string
		outbounds map[string]adapter.Outbound
		message   string
	}{
		{"an unknown tag", map[string]adapter.Outbound{}, "outbound detour not found: probe"},
		{
			"an empty direct outbound",
			map[string]adapter.Outbound{"probe": &emptyDirectOutbound{recordingOutbound: newRecordingOutbound("probe")}},
			"detour to an empty direct outbound makes no sense",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			newService := newTestDetourService(t, registerOutbounds(service.ContextWithDefaultRegistry(context.Background()), test.outbounds))
			require.NoError(t, newService.Start(adapter.StartStateInitialize))
			require.ErrorContains(t, newService.Start(adapter.StartStateStart), test.message)
		})
	}

	t.Run("no detour: nothing to initialize", func(t *testing.T) {
		newService := newTestService(t, service.ContextWithDefaultRegistry(context.Background()), &fakeDialer{})
		newService.dialer = newService.tester.dialer
		require.NoError(t, newService.Start(adapter.StartStateStart))
		require.NoError(t, newService.Start(adapter.StartStateStarted))
	})
}

// outboundDialer is what a detour boils down to: the outbound's DialContext.
type outboundDialer struct {
	outbound adapter.Outbound
}

func (d outboundDialer) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	return d.outbound.DialContext(ctx, network, destination)
}

func (d outboundDialer) ListenPacket(context.Context, M.Socksaddr) (net.PacketConn, error) {
	return nil, errors.New("not implemented")
}

// An outbound that only connects on the first write must not ping in 0 ms.
func TestPingConnectsALazyOutbound(t *testing.T) {
	for _, lazy := range []bool{false, true} {
		client, _ := net.Pipe()
		defer client.Close()
		conn := &lazyConn{Conn: client}
		var dialed atomic.Int32
		outbound := &fakeOutbound{
			Adapter: boxOutbound.NewAdapter("direct", "probe", nil, nil),
			dial: func(context.Context, string, M.Socksaddr) (net.Conn, error) {
				dialed.Add(1)
				if lazy {
					return conn, nil
				}
				return conn.Conn, nil
			},
		}

		result := pingAddr(context.Background(), outboundDialer{outbound}, netip.MustParseAddr("104.16.0.7"), latencyOptions{threads: 1, pingTimes: 3, maxLossRate: 1})

		require.Equal(t, 3, result.received)
		require.Equal(t, int32(3), dialed.Load())
		if lazy {
			require.Equal(t, int32(3), conn.writes.Load(), "each probe writes once to make the outbound connect")
		} else {
			require.Zero(t, conn.writes.Load(), "a connected socket is not written to")
		}
	}
}

func TestServiceLifecycle(t *testing.T) {
	dialer := &fakeDialer{}
	ctx := service.ContextWithDefaultRegistry(context.Background())
	newService := newTestService(t, ctx, dialer)

	// Not started: nothing runs.
	require.NoError(t, newService.Start(adapter.StartStateStart))
	newService.Tester().Touch()
	require.Zero(t, dialer.dialCount())
	require.False(t, newService.Tester().Refresh())

	require.NoError(t, newService.Start(adapter.StartStateStarted))
	// Nothing is saved, so the first round starts by itself.
	require.Eventually(t, func() bool { return dialer.dialCount() >= 2 && !newService.Tester().Status().Testing }, 5*time.Second, 10*time.Millisecond)
	require.NotNil(t, newService.Tester().Best())

	// From then on a refresh is what starts a round.
	require.True(t, newService.Tester().Refresh())
	require.True(t, newService.Tester().Status().Testing)
	require.Eventually(t, func() bool { return dialer.dialCount() >= 4 }, 5*time.Second, 10*time.Millisecond)

	require.NoError(t, newService.Close())
	require.NoError(t, newService.Close())
	newService.Tester().Touch()
	newService.InterfaceUpdated(context.Background())
	require.False(t, newService.Tester().Refresh(), "after Close")
	require.Zero(t, newService.Tester().Status().Tag)
	require.True(t, newService.Tester().Status().AutoRefresh)
}

func TestServiceLoadsSavedBestIPAtInitialize(t *testing.T) {
	for _, test := range []struct {
		name   string
		addr   string
		loaded bool
	}{
		{"saved, in range", "104.16.0.7", true},
		{"saved, outside the ranges", "1.2.3.4", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			ctx := filemanager.WithDefault(context.Background(), dir, "", os.Getuid(), os.Getgid())
			ctx = service.ContextWithDefaultRegistry(ctx)
			cacheFile := cachefile.New(ctx, logger.NOP(), option.CacheFileOptions{})
			require.NoError(t, cacheFile.Start(adapter.StartStateInitialize))
			t.Cleanup(func() {
				cacheFile.Close()
			})
			// The entry is the speed test's, not an outbound's.
			require.NoError(t, cacheFile.StoreCloudflareBest(storeKey, &adapter.CloudflareBestSelection{
				Addr: netip.MustParseAddr(test.addr), Delay: 42 * time.Millisecond, Speed: 8.5, Colo: "SJC", Time: time.Now().Add(-time.Hour),
			}))
			service.MustRegister[adapter.CacheFile](ctx, cacheFile)

			newService := newTestService(t, ctx, &fakeDialer{})
			require.Nil(t, newService.Tester().Best())
			require.NoError(t, newService.Start(adapter.StartStateInitialize))
			if test.loaded {
				require.Equal(t, netip.MustParseAddr(test.addr), newService.Tester().Best().Addr)
				require.Equal(t, 8.5, newService.Tester().Best().Speed)
			} else {
				require.Nil(t, newService.Tester().Best())
			}
		})
	}
}
