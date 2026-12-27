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

const (
	homeBSSID  = "00:11:22:33:44:55"
	workBSSID  = "66:77:88:99:aa:bb"
	homeBestIP = "104.16.0.9"
	workBestIP = "104.16.1.7"
	// lastNoWiFiAddr stands for a last best IP saved before per-Wi-Fi results.
	lastNoWiFiAddr = "104.16.0.7"
)

// bothCandidates makes every round pick homeBestIP, since newWiFiDialer refuses
// the other one.
var bothCandidates = []string{homeBestIP + "/32", workBestIP + "/32"}

// newWiFiDialer answers every candidate but workBestIP.
func newWiFiDialer() *fakeDialer {
	work := netip.MustParseAddr(workBestIP)
	return &fakeDialer{dial: func(ctx context.Context, destination M.Socksaddr) (net.Conn, error) {
		if destination.Addr == work {
			return failedDial(ctx, destination)
		}
		return pipeDial(ctx, destination)
	}}
}

// fakeNetwork is the network manager as the tester sees it: the Wi-Fi the
// device is on, and how many times it was asked.
type fakeNetwork struct {
	adapter.NetworkManager
	access sync.Mutex
	bssid  string
	reads  int
}

func newFakeNetwork(bssid string) *fakeNetwork {
	return &fakeNetwork{bssid: bssid}
}

func (n *fakeNetwork) UpdateWIFIState(context.Context) {
	n.access.Lock()
	n.reads++
	n.access.Unlock()
}

func (n *fakeNetwork) WIFIState() adapter.WIFIState {
	n.access.Lock()
	defer n.access.Unlock()
	return adapter.WIFIState{SSID: "test", BSSID: n.bssid}
}

// moveTo puts the device on another Wi-Fi, the way an interface update finds it.
func (n *fakeNetwork) moveTo(bssid string) {
	n.access.Lock()
	n.bssid = bssid
	n.access.Unlock()
}

func (n *fakeNetwork) readCount() int {
	n.access.Lock()
	defer n.access.Unlock()
	return n.reads
}

// savedFor is a selection measured on Wi-Fi bssid, "" for none.
func savedFor(bssid string, addr string) *adapter.CloudflareBestSelection {
	selection := savedSelection(addr)
	selection.BSSID = bssid
	return selection
}

func requireBest(t *testing.T, tester *Tester, addr string, bssid string, msgAndArgs ...any) {
	t.Helper()
	best := tester.Best()
	require.NotNil(t, best)
	require.Equal(t, netip.MustParseAddr(addr), best.Addr, msgAndArgs...)
	require.Equal(t, bssid, best.BSSID, msgAndArgs...)
}

func requireSameAddr(t *testing.T, selection *adapter.CloudflareBestSelection, addr string) {
	t.Helper()
	require.NotNil(t, selection)
	require.Equal(t, netip.MustParseAddr(addr), selection.Addr)
}

// waitFirstRound waits for the round Start runs to publish, when a best IP was
// loaded before it: bestOf would return that one.
func waitFirstRound(t *testing.T, tester *Tester, dialer *fakeDialer, addr string, bssid string) {
	t.Helper()
	require.Eventually(t, func() bool {
		return dialer.dialCount() >= testTesterOptions().pingTimes && !tester.Status().Testing && tester.Best().Addr == netip.MustParseAddr(addr)
	}, 5*time.Second, 10*time.Millisecond, "the first round published")
	requireBest(t, tester, addr, bssid)
}

func TestTesterKeepsBestIPPerWiFi(t *testing.T) {
	home := savedFor(homeBSSID, lastNoWiFiAddr)
	work := savedFor(workBSSID, workBestIP)

	newOptions := func(autoRefresh bool) TesterOptions {
		options := testTesterOptions()
		options.autoRefreshDisabled = !autoRefresh
		options.retestGap = 0
		return options
	}

	t.Run("start on a Wi-Fi tested before", func(t *testing.T) {
		dialer := &fakeDialer{}
		store := newFakeStore(home)
		store.saved[networkStoreKey(workBSSID)] = work
		tester := newTestTester(t, dialer, newOptions(false), testBlocks...)
		tester.network = newFakeNetwork(workBSSID)
		tester.Load(store)
		requireBest(t, tester, lastNoWiFiAddr, homeBSSID, "the last best IP is what is loaded")

		tester.Start()
		require.Eventually(t, func() bool { return tester.Best().Addr == work.Addr }, 5*time.Second, 10*time.Millisecond,
			"the best IP measured on this Wi-Fi is switched to")
		requireBest(t, tester, workBestIP, workBSSID)
		require.Zero(t, dialer.dialCount(), "nothing is tested with automatic tests off")
		_, stores := store.counts()
		require.Zero(t, stores, "and nothing is saved")
	})

	t.Run("start on a Wi-Fi never tested", func(t *testing.T) {
		dialer := &fakeDialer{}
		tester := newTestTester(t, dialer, newOptions(false), testBlocks...)
		network := newFakeNetwork(workBSSID)
		tester.network = network
		tester.Load(newFakeStore(home))
		tester.Start()
		require.Eventually(t, func() bool { return network.readCount() > 0 }, 5*time.Second, 10*time.Millisecond)
		requireBest(t, tester, lastNoWiFiAddr, homeBSSID, "the previous best IP serves the new Wi-Fi")
		require.Zero(t, dialer.dialCount())
	})

	t.Run("a last best IP that names no Wi-Fi is kept everywhere", func(t *testing.T) {
		tester := newTestTester(t, &fakeDialer{}, newOptions(false), testBlocks...)
		tester.network = newFakeNetwork(workBSSID)
		tester.Load(newFakeStore(savedSelection(lastNoWiFiAddr)))
		tester.Start()
		requireBest(t, tester, lastNoWiFiAddr, "", "an entry from before per-Wi-Fi results is switched for nothing")
	})

	t.Run("a round is saved for its Wi-Fi", func(t *testing.T) {
		dialer := newWiFiDialer()
		store := newFakeStore()
		tester := newTestTester(t, dialer, newOptions(true), bothCandidates...)
		tester.network = newFakeNetwork(homeBSSID)
		tester.Load(store)
		tester.Start()
		waitFirstRound(t, tester, dialer, homeBestIP, homeBSSID)

		requireSameAddr(t, store.selection(networkStoreKey(homeBSSID)), homeBestIP)
		last := store.selection(storeKey)
		requireSameAddr(t, last, homeBestIP)
		require.Equal(t, homeBSSID, last.BSSID)
		_, stores := store.counts()
		require.Equal(t, 2, stores, "once for the Wi-Fi, once as the last one")
	})

	t.Run("interface update to a Wi-Fi tested before", func(t *testing.T) {
		dialer := newWiFiDialer()
		store := newFakeStore(home)
		store.saved[networkStoreKey(workBSSID)] = work
		network := newFakeNetwork(homeBSSID)
		tester := newTestTester(t, dialer, newOptions(true), bothCandidates...)
		tester.network = network
		tester.Load(store)
		tester.Start()
		waitFirstRound(t, tester, dialer, homeBestIP, homeBSSID)
		requireSameAddr(t, store.selection(networkStoreKey(homeBSSID)), homeBestIP)
		perRound := dialer.dialCount()

		network.moveTo(workBSSID)
		tester.InterfaceUpdated()
		requireBest(t, tester, workBestIP, workBSSID, "switched at once, before any round")
		time.Sleep(100 * time.Millisecond)
		require.Equal(t, perRound, dialer.dialCount(), "not in use: no round follows the update")
		_, stores := store.counts()
		require.Equal(t, 2, stores, "a switch saves nothing")
	})

	t.Run("interface update to a Wi-Fi never tested", func(t *testing.T) {
		dialer := newWiFiDialer()
		network := newFakeNetwork(homeBSSID)
		tester := newTestTester(t, dialer, newOptions(true), bothCandidates...)
		tester.network = network
		tester.Load(newFakeStore(home))
		tester.Start()
		waitFirstRound(t, tester, dialer, homeBestIP, homeBSSID)

		network.moveTo(workBSSID)
		tester.InterfaceUpdated()
		requireBest(t, tester, homeBestIP, homeBSSID, "the previous best IP serves the new Wi-Fi")
	})

	t.Run("the round after the update is saved for the new Wi-Fi", func(t *testing.T) {
		dialer := newWiFiDialer()
		store := newFakeStore(home)
		network := newFakeNetwork(homeBSSID)
		tester := newTestTester(t, dialer, newOptions(true), bothCandidates...)
		tester.network = network
		tester.Load(store)
		tester.Start()
		waitFirstRound(t, tester, dialer, homeBestIP, homeBSSID)

		tester.Touch()
		network.moveTo(workBSSID)
		tester.InterfaceUpdated()
		require.Eventually(t, func() bool {
			return store.selection(networkStoreKey(workBSSID)) != nil
		}, 5*time.Second, 10*time.Millisecond, "in use: the update starts a round")
		requireBest(t, tester, homeBestIP, workBSSID)
		require.Equal(t, workBSSID, store.selection(storeKey).BSSID)
	})

	t.Run("a Wi-Fi change without an interface update", func(t *testing.T) {
		// Roaming to another access point leaves the interface as it is: the
		// periodic round, or the first connection after an idle period, sees it.
		dialer := newWiFiDialer()
		options := newOptions(true)
		options.interval = 50 * time.Millisecond
		options.idleTimeout = time.Minute
		tester := newTestTester(t, dialer, options, bothCandidates...)
		network := newFakeNetwork(homeBSSID)
		tester.network = network
		store := newFakeStore()
		store.saved[networkStoreKey(workBSSID)] = work
		tester.Load(store)
		tester.Start()
		bestOf(t, tester)
		// From now on rounds reach nothing, so only the switch can change the best IP.
		dialer.dial = failedDial
		tester.Touch()
		network.moveTo(workBSSID)
		require.Eventually(t, func() bool { return tester.Best().Addr == netip.MustParseAddr(workBestIP) }, 5*time.Second, 10*time.Millisecond,
			"the next round switches to the Wi-Fi's own best IP first")
		requireBest(t, tester, workBestIP, workBSSID)
	})

	t.Run("no network manager: nothing is attached to a Wi-Fi", func(t *testing.T) {
		store := newFakeStore()
		store.saved[networkStoreKey(workBSSID)] = work
		tester := newTestTester(t, newWiFiDialer(), newOptions(true), bothCandidates...)
		tester.Load(store)
		tester.Start()
		waitFirstRound(t, tester, tester.dialer.(*fakeDialer), homeBestIP, "")
		_, stores := store.counts()
		require.Equal(t, 1, stores)
		tester.InterfaceUpdated()
		requireBest(t, tester, homeBestIP, "")
	})
}
