package cloudflarebest

import (
	"context"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/sagernet/sing-box/adapter"
	M "github.com/sagernet/sing/common/metadata"

	"github.com/stretchr/testify/require"
)

// fakeStore is the tester's narrow store interface with a map behind it.
type fakeStore struct {
	access  sync.Mutex
	saved   map[string]*adapter.CloudflareBestSelection
	loads   int
	stores  int
	deletes int
}

func newFakeStore(selections ...*adapter.CloudflareBestSelection) *fakeStore {
	store := &fakeStore{saved: make(map[string]*adapter.CloudflareBestSelection)}
	for _, selection := range selections {
		store.saved[storeKey] = selection
	}
	return store
}

func (s *fakeStore) LoadCloudflareBest(tag string) *adapter.CloudflareBestSelection {
	s.access.Lock()
	defer s.access.Unlock()
	s.loads++
	return s.saved[tag]
}

func (s *fakeStore) StoreCloudflareBest(tag string, selection *adapter.CloudflareBestSelection) error {
	s.access.Lock()
	defer s.access.Unlock()
	s.stores++
	s.saved[tag] = selection
	return nil
}

func (s *fakeStore) DeleteCloudflareBest(tag string) error {
	s.access.Lock()
	defer s.access.Unlock()
	s.deletes++
	delete(s.saved, tag)
	return nil
}

// selection returns the saved selection for tag, like a reader would.
func (s *fakeStore) selection(tag string) *adapter.CloudflareBestSelection {
	s.access.Lock()
	defer s.access.Unlock()
	return s.saved[tag]
}

func (s *fakeStore) counts() (loads, stores, deletes int) {
	s.access.Lock()
	defer s.access.Unlock()
	return s.loads, s.stores, s.deletes
}

func savedSelection(addr string) *adapter.CloudflareBestSelection {
	return &adapter.CloudflareBestSelection{
		Addr:  netip.MustParseAddr(addr),
		Delay: 42 * time.Millisecond,
		Speed: 8.5,
		Colo:  "SJC",
		Time:  time.Now().Add(-time.Hour),
	}
}

func TestTesterLoadsSavedBestIP(t *testing.T) {
	dialer := &fakeDialer{}
	store := newFakeStore(savedSelection("104.16.0.7"))
	tester := newTestTester(t, dialer, testTesterOptions(), testBlocks...)
	tester.Load(store)

	// Usable before any round has run.
	best := tester.Best()
	require.NotNil(t, best)
	require.Equal(t, netip.MustParseAddr("104.16.0.7"), best.Addr)
	require.Equal(t, 8.5, best.Speed)
	require.Equal(t, "SJC", best.Colo)
	require.Zero(t, dialer.dialCount())

	// The first round replaces it, in memory and in the store.
	tester.Start()
	require.Eventually(t, func() bool {
		_, stores, _ := store.counts()
		return stores == 1
	}, 5*time.Second, 10*time.Millisecond)
	best = tester.Best()
	stored := store.selection(storeKey)
	require.NotNil(t, stored)
	require.Equal(t, best.Addr, stored.Addr)
	require.Equal(t, best.Speed, stored.Speed)
	require.WithinDuration(t, time.Now(), stored.Time, 5*time.Second)
	require.False(t, best.At.IsZero())
	loads, stores, deletes := store.counts()
	require.Equal(t, 1, loads)
	require.Equal(t, 1, stores)
	require.Zero(t, deletes)
}

func TestTesterIgnoresSavedBestIPOutsideRanges(t *testing.T) {
	store := newFakeStore(savedSelection("1.2.3.4"))
	tester := newTestTester(t, &fakeDialer{}, testTesterOptions(), testBlocks...)
	tester.Load(store)
	require.Nil(t, tester.Best())
	_, stores, deletes := store.counts()
	require.Zero(t, stores)
	require.Zero(t, deletes)
}

func TestTesterWithoutStore(t *testing.T) {
	tester := newTestTester(t, &fakeDialer{}, testTesterOptions(), testBlocks...)
	tester.Load(nil)
	tester.Start()
	require.NotNil(t, bestOf(t, tester), "no cache file is not an error")
}

func TestTesterAutoRefreshDisabled(t *testing.T) {
	newOptions := func() TesterOptions {
		options := testTesterOptions()
		options.autoRefreshDisabled = true
		options.retestGap = 0
		return options
	}
	perRound := len(testBlocks) * testTesterOptions().pingTimes

	t.Run("nothing saved: one round, then nothing automatic", func(t *testing.T) {
		dialer := &fakeDialer{}
		tester := newTestTester(t, dialer, newOptions(), testBlocks...)
		tester.Load(newFakeStore())
		tester.Start()
		bestOf(t, tester)
		require.Equal(t, perRound, dialer.dialCount(), "the single automatic round")

		tester.Touch()
		tester.InterfaceUpdated()
		time.Sleep(150 * time.Millisecond)
		require.Equal(t, perRound, dialer.dialCount(), "no periodic, interface-change or idle round")
	})

	t.Run("nothing saved and the round finds nothing: no retry", func(t *testing.T) {
		dialer := &fakeDialer{dial: failedDial}
		tester := newTestTester(t, dialer, newOptions(), testBlocks...)
		tester.Load(newFakeStore())
		tester.Start()
		tester.Touch()
		require.Eventually(t, func() bool { return dialer.dialCount() >= perRound }, 5*time.Second, 10*time.Millisecond)
		time.Sleep(200 * time.Millisecond)
		require.Equal(t, perRound, dialer.dialCount())
		require.Nil(t, tester.Best())
		require.Equal(t, "no reachable ip", tester.Status().LastError)
	})

	t.Run("saved: nothing until Refresh", func(t *testing.T) {
		dialer := &fakeDialer{}
		store := newFakeStore(savedSelection("104.16.0.7"))
		tester := newTestTester(t, dialer, newOptions(), testBlocks...)
		tester.Load(store)
		tester.Start()
		tester.Touch()
		tester.InterfaceUpdated()
		time.Sleep(150 * time.Millisecond)
		require.Zero(t, dialer.dialCount())
		require.Equal(t, netip.MustParseAddr("104.16.0.7"), tester.Best().Addr)
		require.False(t, tester.Status().AutoRefresh)

		require.True(t, tester.Refresh())
		require.Eventually(t, func() bool { return dialer.dialCount() >= perRound }, 5*time.Second, 10*time.Millisecond)
		_, stores, _ := store.counts()
		require.Equal(t, 1, stores, "the manual refresh replaces the saved result")
	})

	t.Run("drop deletes the saved copy and requests nothing", func(t *testing.T) {
		dialer := &fakeDialer{}
		store := newFakeStore(savedSelection("104.16.0.7"))
		tester := newTestTester(t, dialer, newOptions(), testBlocks...)
		tester.Load(store)
		tester.Start()
		sel := tester.Best()
		for range MaxConsecutiveFailures {
			tester.RecordFailure(sel)
		}
		require.Nil(t, tester.Best())
		_, stores, deletes := store.counts()
		require.Zero(t, stores)
		require.Equal(t, 1, deletes)
		require.Nil(t, store.selection(storeKey))
		time.Sleep(100 * time.Millisecond)
		require.Zero(t, dialer.dialCount(), "no automatic round after a drop")
	})
}

func TestTesterDropDeletesSavedCopyWithAutoRefresh(t *testing.T) {
	store := newFakeStore()
	dialer := &fakeDialer{}
	tester := newTestTester(t, dialer, testTesterOptions(), testBlocks...)
	tester.Load(store)
	tester.Start()
	sel := bestOf(t, tester)
	for range MaxConsecutiveFailures {
		tester.RecordFailure(sel)
	}
	_, stores, deletes := store.counts()
	require.Equal(t, 1, stores)
	require.Equal(t, 1, deletes)
	require.Nil(t, store.selection(storeKey))
	require.Equal(t, "best ip dropped after failed connections", tester.Status().LastError)
}

func TestTesterRefresh(t *testing.T) {
	dialer := &fakeDialer{}
	options := testTesterOptions()
	options.retestGap = 400 * time.Millisecond
	tester := newTestTester(t, dialer, options, testBlocks...)
	perRound := len(testBlocks) * options.pingTimes

	require.False(t, tester.Refresh(), "before Start")

	tester.Start()
	bestOf(t, tester)
	require.Equal(t, perRound, dialer.dialCount())

	tester.request() // arms the retest timer: the gap has just begun
	require.True(t, tester.Refresh(), "a refresh ignores the gap and replaces the pending retest")
	require.Eventually(t, func() bool { return dialer.dialCount() >= 2*perRound }, 3*time.Second, 10*time.Millisecond)
	time.Sleep(600 * time.Millisecond)
	require.Equal(t, 2*perRound, dialer.dialCount(), "the replaced timer does not add a third round")

	tester.Close()
	require.False(t, tester.Refresh(), "after Close")
}

func TestTesterRefreshIgnoredWhileRunning(t *testing.T) {
	dialer := &fakeDialer{dial: func(ctx context.Context, destination M.Socksaddr) (net.Conn, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	options := testTesterOptions()
	options.threads = 1
	tester := newTestTester(t, dialer, options, testBlocks...)
	tester.Start()
	require.Eventually(t, func() bool { return dialer.dialCount() >= 1 }, 5*time.Second, 10*time.Millisecond)

	require.False(t, tester.Refresh(), "a round is already running")
	status := tester.Status()
	require.True(t, status.Testing)
	require.False(t, status.RoundStartedAt.IsZero())
	require.Empty(t, status.Tag, "the tester has no tag; each outbound reports its own")
	require.True(t, status.AutoRefresh)

	tester.Close()
	require.Eventually(t, func() bool { return !tester.Status().Testing }, 5*time.Second, 10*time.Millisecond)
}

func TestTesterStatus(t *testing.T) {
	t.Run("saved", func(t *testing.T) {
		saved := savedSelection("104.16.0.7")
		tester := newTestTester(t, &fakeDialer{}, testTesterOptions(), testBlocks...)
		tester.Load(newFakeStore(saved))
		status := tester.Status()
		require.False(t, status.Testing)
		require.NotNil(t, status.Selection, "the saved best IP is reported")
		require.Equal(t, saved.Addr, status.Selection.Addr)
		require.Equal(t, saved.Speed, status.Selection.Speed)
		require.True(t, saved.Time.Equal(status.Selection.Time))
	})

	t.Run("empty", func(t *testing.T) {
		tester := newTestTester(t, &fakeDialer{dial: failedDial}, testTesterOptions(), testBlocks...)
		require.Nil(t, tester.Status().Selection)
		tester.Start()
		require.Eventually(t, func() bool { return tester.Status().LastError != "" }, 5*time.Second, 10*time.Millisecond)
		require.Equal(t, "no reachable ip", tester.Status().LastError)
	})
}
