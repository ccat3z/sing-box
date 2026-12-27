package cloudflarebest

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common/json/badoption"
	M "github.com/sagernet/sing/common/metadata"

	"github.com/stretchr/testify/require"
)

var testBlocks = []string{"104.16.0.0/24", "104.16.1.0/24", "104.16.2.0/24"}

func newTestTester(t *testing.T, dialer *fakeDialer, options TesterOptions, lines ...string) *Tester {
	t.Helper()
	tester := NewTester(context.Background(), testLogger(), dialer, options, mustPrefixes(t, lines...), nil, nil)
	t.Cleanup(func() {
		tester.Close()
	})
	return tester
}

func inTestBlocks(addr netip.Addr) bool {
	for _, block := range testBlocks {
		if netip.MustParsePrefix(block).Contains(addr) {
			return true
		}
	}
	return false
}

func TestTesterSelectsBest(t *testing.T) {
	dialer := &fakeDialer{}
	options := testTesterOptions()
	tester := newTestTester(t, dialer, options, testBlocks...)
	tester.Start()
	best := bestOf(t, tester)

	require.True(t, inTestBlocks(best.Addr), "the best IP comes from the configured ranges: %s", best.Addr)
	require.Zero(t, best.Speed, "latency-only rounds have no speed")
	require.Equal(t, len(testBlocks)*options.pingTimes, dialer.dialCount())
	require.NoError(t, tester.Close())
}

func TestTesterDownloadPicksTheFastest(t *testing.T) {
	fast := netip.MustParseAddr("104.16.0.1")
	slow := netip.MustParseAddr("104.16.0.2")
	fastDial, tlsConfig := newTestTLSServer(t, streamHandler("7bd32409eda7b020-SJC"))
	slowDial, _ := newTestTLSServer(t, func(writer http.ResponseWriter, _ *http.Request) {
		chunk := make([]byte, 1024)
		for {
			if _, err := writer.Write(chunk); err != nil {
				return
			}
			writer.(http.Flusher).Flush()
			time.Sleep(20 * time.Millisecond)
		}
	})
	newDialer := func() *fakeDialer {
		return &fakeDialer{dial: func(ctx context.Context, destination M.Socksaddr) (net.Conn, error) {
			if destination.Addr == fast {
				return fastDial(ctx, destination)
			}
			return slowDial(ctx, destination)
		}}
	}
	newOptions := func() TesterOptions {
		options := testTesterOptions()
		options.downloadDisabled = false
		options.downloadURL = &url.URL{Scheme: "https", Host: "example.com", Path: "/"}
		options.downloadCount = 2
		options.downloadTime = 300 * time.Millisecond
		return options
	}
	// Both candidates answer at once, so only the download test can tell them
	// apart.
	lines := []string{"104.16.0.2/32", "104.16.0.1/32"}

	t.Run("by speed", func(t *testing.T) {
		tester := newTestTester(t, newDialer(), newOptions(), lines...)
		tester.rootPool = tlsConfig.RootCAs
		tester.Start()
		best := bestOf(t, tester)
		require.Equal(t, fast, best.Addr)
		require.Equal(t, "SJC", best.Colo)
		require.Greater(t, best.Speed, 0.0)
	})

	// slow is listed first here, so it is the lowest-latency candidate.
	latencyOrder := func() []rankEntry {
		return []rankEntry{{addr: slow, delay: time.Millisecond}, {addr: fast, delay: 2 * time.Millisecond}}
	}

	t.Run("min_speed", func(t *testing.T) {
		options := newOptions()
		options.minSpeed = 5
		tester := newTestTester(t, newDialer(), options)
		tester.rootPool = tlsConfig.RootCAs
		ranked := tester.download(context.Background(), latencyOrder())
		require.Equal(t, []rankEntry{{addr: fast, delay: 2 * time.Millisecond, speed: ranked[0].speed, colo: "SJC"}}, ranked,
			"only the fast candidate reaches min_speed")
	})

	t.Run("nothing passes", func(t *testing.T) {
		options := newOptions()
		options.minSpeed = 1e9
		tester := newTestTester(t, newDialer(), options)
		tester.rootPool = tlsConfig.RootCAs
		// Both candidates fit in the first batch, so there is nothing left for a second one.
		require.Empty(t, tester.download(context.Background(), latencyOrder()),
			"a candidate that does not pass the download test is never selected")
	})

	t.Run("second batch", func(t *testing.T) {
		dead := []netip.Addr{netip.MustParseAddr("104.16.0.3"), netip.MustParseAddr("104.16.0.4")}
		dialer := newDialer()
		inner := dialer.dial
		dialer.dial = func(ctx context.Context, destination M.Socksaddr) (net.Conn, error) {
			if destination.Addr == dead[0] || destination.Addr == dead[1] {
				return failedDial(ctx, destination)
			}
			return inner(ctx, destination)
		}
		tester := newTestTester(t, dialer, newOptions())
		tester.rootPool = tlsConfig.RootCAs
		ranked := tester.download(context.Background(), []rankEntry{
			{addr: dead[0], delay: time.Millisecond},
			{addr: dead[1], delay: 2 * time.Millisecond},
			{addr: slow, delay: 3 * time.Millisecond},
			{addr: fast, delay: 4 * time.Millisecond},
		})
		require.Len(t, ranked, 2)
		require.Equal(t, fast, ranked[0].addr, "the batch after the dead one is tested and ranked by speed")
		require.Equal(t, slow, ranked[1].addr)
	})
}

func TestTesterSelectsNothingWhenDownloadsFail(t *testing.T) {
	var dials atomic.Int32
	dialer := &fakeDialer{dial: func(ctx context.Context, destination M.Socksaddr) (net.Conn, error) {
		// The pings connect; the download tests cannot.
		if dials.Add(1) > int32(2*testTesterOptions().pingTimes) {
			return failedDial(ctx, destination)
		}
		return pipeDial(ctx, destination)
	}}
	options := testTesterOptions()
	options.downloadDisabled = false
	options.downloadURL = &url.URL{Scheme: "https", Host: "example.com"}
	options.downloadTime = 100 * time.Millisecond
	tester := newTestTester(t, dialer, options, "104.16.0.0/24", "104.16.1.0/24")
	tester.Start()
	require.Eventually(t, func() bool {
		return dialer.dialCount() >= 2*options.pingTimes+2
	}, 5*time.Second, 10*time.Millisecond, "both download tests were attempted")
	time.Sleep(100 * time.Millisecond)
	require.Nil(t, tester.Best(), "an edge that cannot download is not selected")
}

func TestTesterInterfaceUpdateCancelsRound(t *testing.T) {
	var hanging atomic.Bool
	hanging.Store(true)
	dialer := &fakeDialer{dial: func(ctx context.Context, destination M.Socksaddr) (net.Conn, error) {
		if hanging.Load() {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return pipeDial(ctx, destination)
	}}
	options := testTesterOptions()
	options.threads = 1
	tester := newTestTester(t, dialer, options, testBlocks...)
	tester.Start()
	require.Eventually(t, func() bool { return dialer.dialCount() >= 1 }, 5*time.Second, 10*time.Millisecond)

	// Left alone, the hung pings take a second each on the single worker, six
	// in a row; after the update the new round finishes at once.
	hanging.Store(false)
	updated := time.Now()
	tester.InterfaceUpdated()
	best := bestOf(t, tester)
	require.True(t, inTestBlocks(best.Addr))
	require.Less(t, time.Since(updated), 3*time.Second, "the round in flight was cancelled instead of running to its end")
}

func TestTesterStopKeepsBestAndStartsNothing(t *testing.T) {
	var hanging atomic.Bool
	dialer := &fakeDialer{dial: func(ctx context.Context, destination M.Socksaddr) (net.Conn, error) {
		if hanging.Load() {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return pipeDial(ctx, destination)
	}}
	options := testTesterOptions()
	options.threads = 1
	tester := newTestTester(t, dialer, options, testBlocks...)
	tester.Start()
	best := bestOf(t, tester)
	require.False(t, tester.Stop(), "nothing to stop while no round runs")

	// With the pings hanging, the round would last a second per ping on the
	// single worker.
	hanging.Store(true)
	require.True(t, tester.Refresh())
	counted := dialer.dialCount()
	require.Eventually(t, func() bool { return dialer.dialCount() > counted }, 5*time.Second, 10*time.Millisecond, "the round started")
	stopped := time.Now()
	require.True(t, tester.Stop())
	require.Less(t, time.Since(stopped), time.Second, "Stop returns at once")
	require.Same(t, best, tester.Best(), "a stopped round keeps the previous best IP")
	require.Eventually(t, func() bool { return !tester.Status().Testing }, 3*time.Second, 10*time.Millisecond, "the round ended")

	// Unlike a network change, a stopped round is not followed by another one:
	// a new round would show as more dials while the pings still hang.
	settled := dialer.dialCount()
	time.Sleep(200 * time.Millisecond)
	require.Equal(t, settled, dialer.dialCount(), "no round follows the stopped one")
	require.False(t, tester.Stop(), "nothing to stop once the round ended")
	require.Same(t, best, tester.Best())
	require.Empty(t, tester.Status().LastError, "stopping is not a failure")
}

func TestTesterKeepsBestAcrossEmptyRounds(t *testing.T) {
	dialer := &fakeDialer{}
	options := testTesterOptions()
	options.retestGap = 0
	tester := newTestTester(t, dialer, options, testBlocks...)
	tester.Start()
	best := bestOf(t, tester)

	dialer.dial = failedDial
	tester.request()
	require.Eventually(t, func() bool {
		return dialer.dialCount() >= 2*len(testBlocks)*options.pingTimes
	}, 5*time.Second, 10*time.Millisecond)
	require.Same(t, best, tester.Best(), "a round that reaches nothing keeps the previous best IP")
}

func TestTesterRetestGap(t *testing.T) {
	dialer := &fakeDialer{}
	options := testTesterOptions()
	options.retestGap = 400 * time.Millisecond
	tester := newTestTester(t, dialer, options, testBlocks...)
	tester.Start()
	bestOf(t, tester)
	perRound := len(testBlocks) * options.pingTimes
	require.Equal(t, perRound, dialer.dialCount())

	for range 5 {
		tester.request()
	}
	time.Sleep(100 * time.Millisecond)
	require.Equal(t, perRound, dialer.dialCount(), "no round starts inside the gap")

	require.Eventually(t, func() bool {
		return dialer.dialCount() >= 2*perRound
	}, 3*time.Second, 10*time.Millisecond, "the round starts once the gap is over")
	// The requests inside the gap coalesced into the one round the gap allowed.
	time.Sleep(200 * time.Millisecond)
	require.Equal(t, 2*perRound, dialer.dialCount())
}

func TestTesterIdleStopsRounds(t *testing.T) {
	dialer := &fakeDialer{}
	options := testTesterOptions()
	options.interval = 20 * time.Millisecond
	options.idleTimeout = 60 * time.Millisecond
	options.retestGap = 0
	tester := newTestTester(t, dialer, options, testBlocks...)
	tester.Start()
	bestOf(t, tester)
	perRound := len(testBlocks) * options.pingTimes

	// The first connection starts the periodic rounds.
	tester.Touch()
	time.Sleep(400 * time.Millisecond)
	idle := dialer.dialCount()
	require.Greater(t, idle, perRound, "rounds ran while the outbound was in use")
	time.Sleep(300 * time.Millisecond)
	require.Equal(t, idle, dialer.dialCount(), "rounds stop after idle_timeout without traffic")
	require.False(t, tester.active.Load())

	tester.Touch()
	require.Eventually(t, func() bool {
		return dialer.dialCount() > idle
	}, 5*time.Second, 10*time.Millisecond, "the next connection restarts the periodic rounds")
}

func TestTesterClose(t *testing.T) {
	dialer := &fakeDialer{}
	tester := newTestTester(t, dialer, testTesterOptions(), testBlocks...)

	// Before Start, and more than once.
	require.NoError(t, tester.Close())
	require.NoError(t, tester.Close())
	tester.Start()
	tester.Touch()
	time.Sleep(100 * time.Millisecond)
	require.Zero(t, dialer.dialCount())
	require.Nil(t, tester.Best())
	require.False(t, tester.started.Load())
}

func TestTesterOptions(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		config, prefixes, err := NewTesterOptions(&option.CloudflareBestServiceOptions{})
		require.NoError(t, err)
		require.Len(t, prefixes, len(DefaultRanges))
		require.Equal(t, TesterOptions{
			threads:       defaultThreads,
			pingTimes:     defaultPingTimes,
			maxLossRate:   1,
			downloadURL:   mustURL(t, defaultDownloadURL),
			downloadCount: defaultDownloadCount,
			downloadTime:  defaultDownloadTime,
			interval:      C.DefaultCloudflareBestInterval,
			idleTimeout:   C.DefaultURLTestIdleTimeout,
			retestGap:     retestGap,
		}, config)
	})

	t.Run("explicit values", func(t *testing.T) {
		config, prefixes, err := NewTesterOptions(&option.CloudflareBestServiceOptions{
			Ranges:              []string{"104.16.0.0/16"},
			MaxLossRate:         ptrOf(float32(0)),
			MaxDelay:            badoption.Duration(time.Second),
			MinDelay:            badoption.Duration(10 * time.Millisecond),
			DownloadCount:       3,
			AutoRefreshDisabled: true,
		})
		require.NoError(t, err)
		require.Equal(t, []netip.Prefix{netip.MustParsePrefix("104.16.0.0/16")}, prefixes)
		require.Zero(t, config.maxLossRate, "an explicit 0 is kept, it is not the default")
		require.Equal(t, time.Second, config.maxDelay)
		require.Equal(t, 10*time.Millisecond, config.minDelay)
		require.Equal(t, 3, config.downloadCount)
		require.True(t, config.autoRefreshDisabled)
	})

	for _, test := range []struct {
		name    string
		options option.CloudflareBestServiceOptions
		message string
	}{
		{"threads", option.CloudflareBestServiceOptions{Threads: 1001}, "threads"},
		{"ping_times", option.CloudflareBestServiceOptions{PingTimes: -1}, "ping_times"},
		{"max_loss_rate", option.CloudflareBestServiceOptions{MaxLossRate: ptrOf(float32(1.5))}, "max_loss_rate"},
		{"delay", option.CloudflareBestServiceOptions{MaxDelay: badoption.Duration(time.Second), MinDelay: badoption.Duration(2 * time.Second)}, "max_delay"},
		{"download_url scheme", option.CloudflareBestServiceOptions{DownloadURL: "http://example.com/"}, "download_url"},
		{"download_url port", option.CloudflareBestServiceOptions{DownloadURL: "https://example.com:8443/"}, "download_url"},
		{"download_count", option.CloudflareBestServiceOptions{DownloadCount: -1}, "download_count"},
		{"min_speed", option.CloudflareBestServiceOptions{MinSpeed: -1}, "min_speed"},
		{"interval", option.CloudflareBestServiceOptions{Interval: badoption.Duration(-time.Second)}, "interval"},
		{"idle_timeout", option.CloudflareBestServiceOptions{IdleTimeout: badoption.Duration(-time.Second)}, "idle_timeout"},
		{"ranges", option.CloudflareBestServiceOptions{Ranges: []string{"example.com"}}, "invalid range"},
		{"too wide", option.CloudflareBestServiceOptions{Ranges: []string{"1.0.0.0/7"}}, "too many candidates"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, _, err := NewTesterOptions(&test.options)
			require.ErrorContains(t, err, test.message)
		})
	}
}

func mustURL(t *testing.T, rawURL string) *url.URL {
	t.Helper()
	parsed, err := url.Parse(rawURL)
	require.NoError(t, err)
	return parsed
}

func ptrOf[T any](value T) *T {
	return &value
}
