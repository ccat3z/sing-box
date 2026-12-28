package cloudflarebest

import (
	"cmp"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/common/urltest"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common"
	E "github.com/sagernet/sing/common/exceptions"
	F "github.com/sagernet/sing/common/format"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/common/ntp"
	"github.com/sagernet/sing/common/x/list"
	"github.com/sagernet/sing/service"
	"github.com/sagernet/sing/service/pause"
)

// CloudflareSpeedTest's defaults, except for the download stage: it downloads
// from 10 IPs for 10s each, which is too much for a phone, so this runs 5 x 5s.
const (
	defaultThreads   = 200
	maxThreads       = 1000
	defaultPingTimes = 4
	// defaultDownloadURL is CloudflareSpeedTest's default too: a third-party
	// redirector on Cloudflare. Cloudflare keeps some of its IPs for its own
	// services: they answer its hostnames and refuse any other with 403, so a
	// first hop to a third-party one makes them fail instead of being selected.
	defaultDownloadURL   = "https://cf.xiu2.xyz/url"
	defaultDownloadCount = 5
	defaultDownloadTime  = 5 * time.Second

	// progressNotifyInterval is how often at most the apps are told that a
	// stage moved; a stage change and the end of a round are always reported.
	progressNotifyInterval = time.Second
	// progressSteps is how many steps a stage is reported in, and how wide the
	// progress bar in the log is.
	progressSteps = 10

	// retestGap is the minimum distance between two rounds (except the first),
	// so interface flapping or oom-killer resets cannot start a storm of
	// download tests.
	retestGap = time.Minute
)

type TesterOptions struct {
	threads          int
	pingTimes        int
	maxDelay         time.Duration
	minDelay         time.Duration
	maxLossRate      float32
	downloadDisabled bool
	downloadURL      *url.URL
	downloadCount    int
	downloadTime     time.Duration
	minSpeed         float64
	interval         time.Duration
	idleTimeout      time.Duration
	retestGap        time.Duration
	// autoRefreshDisabled turns off every automatic round: the periodic and the
	// interface-change ones. Only the startup round (when nothing is saved) and
	// Refresh() test then.
	autoRefreshDisabled bool
}

// NewTesterOptions applies the defaults to options, validates it and parses the
// candidate ranges.
func NewTesterOptions(options *option.CloudflareBestServiceOptions) (TesterOptions, []netip.Prefix, error) {
	config := TesterOptions{
		threads:          options.Threads,
		pingTimes:        options.PingTimes,
		maxDelay:         time.Duration(options.MaxDelay),
		minDelay:         time.Duration(options.MinDelay),
		maxLossRate:      1,
		downloadDisabled: options.DownloadDisabled,
		downloadCount:    options.DownloadCount,
		downloadTime:     time.Duration(options.DownloadTime),
		minSpeed:         options.MinSpeed,
		interval:         time.Duration(options.Interval),
		idleTimeout:      time.Duration(options.IdleTimeout),
		retestGap:        retestGap,

		autoRefreshDisabled: options.AutoRefreshDisabled,
	}
	if config.threads == 0 {
		config.threads = defaultThreads
	}
	if config.threads < 1 || config.threads > maxThreads {
		return config, nil, E.New("threads must be between 1 and ", maxThreads)
	}
	if config.pingTimes == 0 {
		config.pingTimes = defaultPingTimes
	}
	if config.pingTimes < 1 {
		return config, nil, E.New("ping_times must be positive")
	}
	if options.MaxLossRate != nil {
		config.maxLossRate = *options.MaxLossRate
	}
	if config.maxLossRate < 0 || config.maxLossRate > 1 {
		return config, nil, E.New("max_loss_rate must be between 0 and 1")
	}
	if config.maxDelay != 0 && config.maxDelay < config.minDelay {
		return config, nil, E.New("max_delay must not be less than min_delay")
	}
	downloadURL := options.DownloadURL
	if downloadURL == "" {
		downloadURL = defaultDownloadURL
	}
	parsedURL, err := checkDownloadURL(downloadURL)
	if err != nil {
		return config, nil, err
	}
	config.downloadURL = parsedURL
	if config.downloadCount == 0 {
		config.downloadCount = defaultDownloadCount
	}
	if config.downloadCount < 1 {
		return config, nil, E.New("download_count must be positive")
	}
	if config.downloadTime == 0 {
		config.downloadTime = defaultDownloadTime
	}
	if config.downloadTime < 0 {
		return config, nil, E.New("download_time must be positive")
	}
	if config.minSpeed < 0 {
		return config, nil, E.New("min_speed must not be negative")
	}
	if config.interval == 0 {
		config.interval = C.DefaultCloudflareBestInterval
	}
	if config.interval < 0 {
		return config, nil, E.New("interval must be positive")
	}
	if config.idleTimeout == 0 {
		config.idleTimeout = C.DefaultURLTestIdleTimeout
	}
	if config.idleTimeout < 0 {
		return config, nil, E.New("idle_timeout must be positive")
	}
	prefixes, err := parseRanges(options.Ranges)
	if err != nil {
		return config, nil, err
	}
	if len(prefixes) == 0 {
		return config, nil, E.New("ranges must not be empty")
	}
	if _, err = expandPrefixes(prefixes, rand.New(rand.NewPCG(1, 1))); err != nil {
		return config, nil, err
	}
	return config, prefixes, nil
}

// storeKey is the cache key of the last best IP: there is one speed test, so
// one entry, whatever the service or the outbounds are called. It is what a
// start uses and what a network never tested before keeps; networkStoreKey has
// the best IP measured on each network.
const storeKey = C.TypeCloudflareBest

// cellularNetwork is the network of a round measured on mobile data: a Wi-Fi
// is named by its BSSID, which is a MAC address, so this cannot collide.
const cellularNetwork = "cellular"

// networkStoreKey is the cache key of the best IP measured on network, the
// BSSID of a Wi-Fi or cellularNetwork.
func networkStoreKey(network string) string {
	return storeKey + "/" + network
}

// Selection is the best IP of the last finished speed test round. It is never
// dropped on its own: a dial to it that fails fails the connection, and the
// next round replaces it.
type Selection struct {
	Addr  netip.Addr
	At    time.Time
	Delay time.Duration
	Speed float64
	Colo  string
	// Network is the network the round ran on: the BSSID of the Wi-Fi,
	// cellularNetwork on mobile data, "" when the box cannot tell.
	Network string
}

func (s *Selection) Record() *adapter.CloudflareBestSelection {
	return &adapter.CloudflareBestSelection{Addr: s.Addr, Delay: s.Delay, Speed: s.Speed, Colo: s.Colo, Time: s.At, Network: s.Network}
}

type rankEntry struct {
	addr  netip.Addr
	delay time.Duration
	speed float64
	colo  string
}

// Tester runs the speed test rounds in the background and publishes the best IP.
// The periodic rounds only run while an outbound carrying traffic uses it, like urltest.
type Tester struct {
	ctx      context.Context
	logger   log.ContextLogger
	pause    pause.Manager
	dialer   N.Dialer
	options  TesterOptions
	prefixes []netip.Prefix
	// rootPool overrides the box's certificate store for the download test.
	rootPool *x509.CertPool
	// network tells which network the device is on; nil when the box has no
	// network manager, and then no round is attached to one.
	network adapter.NetworkManager
	// store keeps the best IP across restarts; nil when the box has no cache file.
	store       adapter.CloudflareBestStore
	storeAccess sync.Mutex
	heldRound   atomic.Bool
	lastError   common.TypedValue[string]

	access    sync.Mutex
	ticker    *time.Ticker
	pauseHook *list.Element[pause.Callback]
	closeCh   chan struct{}
	closeOnce sync.Once
	started   atomic.Bool
	active    atomic.Bool
	closed    atomic.Bool

	best           atomic.Pointer[Selection]
	generation     atomic.Uint64
	stale          atomic.Bool
	retry          atomic.Bool
	lastActive     common.TypedValue[time.Time]
	lastRoundStart common.TypedValue[time.Time]

	roundAccess sync.Mutex
	running     bool
	pending     bool
	roundCancel context.CancelFunc
	retestTimer *time.Timer
	// progressStage is "" outside a round. It, progressTotal and progressAttempt
	// change only under roundAccess, which Status reads them under. The finished
	// count and the resend timestamp change under progressAccess, which the
	// latency workers take one at a time; a stage that begins resets them under
	// both, so Status never reads a new stage with the previous stage's count.
	progressStage      string
	progressTotal      int
	progressAttempt    int
	progressAccess     sync.Mutex
	progressDone       atomic.Int64
	lastProgressNotify atomic.Int64
}

// NewTester takes the dialer the probes use: the outbound the service names,
// through probeDialer, or anything else in tests, and the network manager it
// reads the Wi-Fi state from, which may be nil.
func NewTester(ctx context.Context, logger log.ContextLogger, dialer N.Dialer, options TesterOptions, prefixes []netip.Prefix, pauseManager pause.Manager, network adapter.NetworkManager) *Tester {
	return &Tester{
		ctx:      ctx,
		logger:   logger,
		pause:    pauseManager,
		dialer:   dialer,
		options:  options,
		prefixes: prefixes,
		network:  network,
		closeCh:  make(chan struct{}),
	}
}

// Start runs the first round. It never blocks. With automatic tests off and a
// saved best IP, there is nothing to run until Refresh(); only the best IP of
// the current network is switched to, if it was tested before. A round switches
// too, before it measures.
func (t *Tester) Start() {
	if t.closed.Load() || t.started.Swap(true) {
		return
	}
	t.lastActive.Store(time.Now())
	if !t.autoRefresh() && t.best.Load() != nil {
		// Reading the network asks the platform, so not on the caller's goroutine.
		go t.applyNetwork()
		return
	}
	if t.paused() {
		t.heldRound.Store(true)
		return
	}
	t.start()
}

// Load takes the store and the best IP a previous run saved, which is used
// from the first connection on. It is called once, before Start.
func (t *Tester) Load(store adapter.CloudflareBestStore) {
	t.store = store
	if store == nil {
		return
	}
	saved := store.LoadCloudflareBest(storeKey)
	if saved == nil {
		return
	}
	// The ranges may have changed since it was measured.
	if !t.inRanges(saved.Addr) {
		t.logger.Debug("saved best ip ", saved.Addr, " is outside the configured ranges, ignored")
		return
	}
	t.best.Store(&Selection{Addr: saved.Addr, At: saved.Time, Delay: saved.Delay, Speed: saved.Speed, Colo: saved.Colo, Network: saved.Network})
	t.logger.Info("loaded best ip ", saved.Addr, " (", describeSpeed(saved.Speed), ", colo ", describeColo(saved.Colo),
		", selected ", time.Since(saved.Time).Round(time.Second), " ago) from cache", describeNetwork(saved.Network))
	t.notify()
}

func (t *Tester) inRanges(addr netip.Addr) bool {
	return slices.ContainsFunc(t.prefixes, func(prefix netip.Prefix) bool {
		return prefix.Contains(addr)
	})
}

// currentNetwork is the network the device is on, as the saved results are
// keyed: the BSSID of its Wi-Fi, cellularNetwork when the default interface is
// mobile data (whatever the Wi-Fi state says: the probes take the default
// interface), "" when there is no telling, like on a wired network.
func (t *Tester) currentNetwork() string {
	if t.network == nil {
		return ""
	}
	// Read the Wi-Fi state rather than trust the last value: nothing else may
	// have asked since the device moved to another Wi-Fi.
	t.network.UpdateWIFIState(t.ctx)
	if iface := t.network.DefaultNetworkInterface(); iface != nil && iface.Type == C.InterfaceTypeCellular {
		return cellularNetwork
	}
	return t.network.WIFIState().BSSID
}

// applyNetwork makes the best IP the one measured on the current network, when
// the test ran there before and the one in use was measured elsewhere. On a
// network never tested the best IP in use stays, until a round measures it. It
// reports whether it switched.
func (t *Tester) applyNetwork() bool {
	network := t.currentNetwork()
	if network == "" {
		return false
	}
	t.storeAccess.Lock()
	store := t.store
	best := t.best.Load()
	if store == nil || (best != nil && best.Network == network) {
		t.storeAccess.Unlock()
		return false
	}
	saved := store.LoadCloudflareBest(networkStoreKey(network))
	if saved == nil || !t.inRanges(saved.Addr) || (best != nil && best.Addr == saved.Addr) {
		t.storeAccess.Unlock()
		return false
	}
	selection := &Selection{Addr: saved.Addr, At: saved.Time, Delay: saved.Delay, Speed: saved.Speed, Colo: saved.Colo, Network: network}
	t.best.Store(selection)
	t.storeAccess.Unlock()
	t.logger.Info("switched to the best ip ", saved.Addr, " (", describeSpeed(saved.Speed), ", colo ", describeColo(saved.Colo),
		", selected ", time.Since(saved.Time).Round(time.Second), " ago) saved for ", networkName(network))
	t.notify()
	return true
}

// Best returns the best IP of the last finished speed test round, nil if there is none.
func (t *Tester) Best() *Selection {
	return t.best.Load()
}

// SetBest makes sel the best IP, without a speed test round.
func (t *Tester) SetBest(sel *Selection) {
	t.best.Store(sel)
}

// Refresh starts a round now, whatever the automatic schedule says, and returns
// at once. It reports false when the request was ignored: a round is already
// running, or the tester is not running.
func (t *Tester) Refresh() bool {
	if t.closed.Load() || !t.started.Load() || t.paused() {
		return false
	}
	t.roundAccess.Lock()
	if t.running {
		t.roundAccess.Unlock()
		return false
	}
	// It replaces an automatic retest that was still waiting for the gap.
	if t.retestTimer != nil {
		t.retestTimer.Stop()
		t.retestTimer = nil
	}
	t.running = true
	t.pending = false
	t.roundAccess.Unlock()
	go t.runLoop()
	return true
}

// Stop cancels the round in flight and returns at once. It reports false when
// no round is running. Whatever was selected before stays selected: a
// cancelled round publishes nothing, and unlike a network change it does not
// make another round follow. The automatic schedule goes on unchanged.
func (t *Tester) Stop() bool {
	t.roundAccess.Lock()
	defer t.roundAccess.Unlock()
	if !t.running {
		return false
	}
	t.cancelRound()
	return true
}

// Status reports the tester's state. Tag is left empty: the service has no
// outbound tag, and each outbound fills in its own.
func (t *Tester) Status() adapter.CloudflareBestStatus {
	status := adapter.CloudflareBestStatus{AutoRefresh: t.autoRefresh(), LastError: t.lastError.Load()}
	t.roundAccess.Lock()
	status.Testing = t.running
	if status.Testing {
		status.RoundStartedAt = t.lastRoundStart.Load()
		if t.progressStage != "" {
			status.Progress = &adapter.CloudflareBestProgress{
				Stage:     t.progressStage,
				Completed: int(min(t.progressDone.Load(), int64(t.progressTotal))),
				Total:     t.progressTotal,
				Attempt:   t.progressAttempt,
			}
		}
	}
	t.roundAccess.Unlock()
	if best := t.best.Load(); best != nil {
		status.Selection = best.Record()
	}
	return status
}

func (t *Tester) autoRefresh() bool {
	return !t.options.autoRefreshDisabled
}

// notify makes the daemon resend its outbound lists, which carry the status.
func (t *Tester) notify() {
	if history := service.PtrFromContext[urltest.HistoryStorage](t.ctx); history != nil {
		history.NotifyUpdated()
	}
}

// stageProgress starts a stage of total items and reports it at once.
func (t *Tester) stageProgress(stage string, total, attempt int) {
	t.progressAccess.Lock()
	t.roundAccess.Lock()
	t.progressStage, t.progressTotal, t.progressAttempt = stage, total, attempt
	t.progressDone.Store(0)
	t.lastProgressNotify.Store(0)
	t.roundAccess.Unlock()
	t.progressAccess.Unlock()
	t.notify()
}

// completeProgress moves the finished count of the stage to done, calls report
// with the range that was crossed, and has the status resent at most once per
// progressNotifyInterval.
//
// The latency workers call it concurrently and finish out of order. All of it
// happens under one lock: a count that was already overtaken moves nothing and
// reports nothing, the call that overtook it reports the whole range it crossed,
// and the reports of two calls cannot interleave. So a caller that logs the
// items previous+1..done logs each exactly once, in order.
//
// The resend needs no timer: one inside the interval is dropped, and the end
// of a stage and of a round are always reported, so the last state is never
// one of them.
func (t *Tester) completeProgress(done int, report func(previous, done int)) {
	t.progressAccess.Lock()
	defer t.progressAccess.Unlock()
	previous := int(t.progressDone.Load())
	if done <= previous {
		return
	}
	t.progressDone.Store(int64(done))
	if report != nil {
		report(previous, done)
	}
	if now := time.Now().UnixNano(); now-t.lastProgressNotify.Load() >= int64(progressNotifyInterval) {
		t.lastProgressNotify.Store(now)
		t.notify()
	}
}

// progressStep is the bar cell done has just reached, and whether it reached
// a new one: each 1/progressSteps of the stage is entered exactly once, and a
// stage with fewer items enters one per item. It depends on done only, so the
// workers can call it concurrently.
func progressStep(done, total int) (int, bool) {
	if total <= 0 || done <= 0 {
		return 0, false
	}
	step := done * progressSteps / total
	return step, step != (done-1)*progressSteps/total
}

// progressPercent is how far done of total is, in whole percent.
func progressPercent(done, total int) int {
	if total <= 0 {
		return 0
	}
	return done * 100 / total
}

// progressBar is a progressSteps wide bar for the log.
func progressBar(done, total int) string {
	if total <= 0 {
		total = 1
	}
	filled := min(done*progressSteps/total, progressSteps)
	return "[" + strings.Repeat("█", filled) + strings.Repeat("░", progressSteps-filled) + "]"
}

// describeFailure is what an error boils down to, for one line of log.
func describeFailure(err error) string {
	for root := errors.Unwrap(err); root != nil; root = errors.Unwrap(err) {
		err = root
	}
	return err.Error()
}

func (t *Tester) Close() error {
	if t.closed.Swap(true) {
		return nil
	}
	t.access.Lock()
	if t.ticker != nil {
		t.ticker.Stop()
		t.ticker = nil
		t.unregisterPauseHook()
	}
	t.active.Store(false)
	t.access.Unlock()
	t.closeOnce.Do(func() {
		close(t.closeCh)
	})
	t.roundAccess.Lock()
	t.pending = false
	t.cancelRound()
	if t.retestTimer != nil {
		t.retestTimer.Stop()
		t.retestTimer = nil
	}
	t.roundAccess.Unlock()
	return nil
}

// Touch marks the speed test as in use and starts the periodic rounds; every
// outbound sharing the tester calls it.
func (t *Tester) Touch() {
	if !t.started.Load() || t.closed.Load() {
		return
	}
	now := time.Now()
	if !t.autoRefresh() {
		// No periodic rounds; only the startup round a pause held back.
		t.lastActive.Store(now)
		if t.heldRound.Swap(false) && !t.paused() {
			t.request()
		}
		return
	}
	if t.active.Load() {
		t.lastActive.Store(now)
		return
	}
	t.access.Lock()
	if t.ticker == nil && t.started.Load() && !t.closed.Load() {
		t.lastActive.Store(now)
		ticker := time.NewTicker(t.options.interval)
		t.ticker = ticker
		if t.pause != nil {
			t.pauseHook = pause.RegisterTicker(t.pause, ticker, t.options.interval, nil)
		}
		t.active.Store(true)
		go t.loopCheck(ticker)
	} else {
		t.lastActive.Store(now)
	}
	t.access.Unlock()
}

// InterfaceUpdated is called after a network change, and the network manager has
// read the Wi-Fi state just before. A network tested before gets its own best
// IP back at once. The connection manager has already closed the probe
// connections, so the round in flight describes the old network: cancel it and
// run a new one. Otherwise the previous best IP stays in use until the new round
// finishes; while it does not work on the new network, connections to it fail.
func (t *Tester) InterfaceUpdated() {
	if t.closed.Load() || !t.started.Load() {
		return
	}
	t.applyNetwork()
	t.invalidate()
	if t.autoRefresh() && t.active.Load() {
		t.request()
	}
}

func (t *Tester) loopCheck(ticker *time.Ticker) {
	// The ticker restarts on the first connection after an idle period: catch up
	// if the network changed or the selection is missing while it was stopped.
	// Moving to another Wi-Fi of the same interface is no interface update, so
	// it is only seen here.
	if t.stale.Swap(false) || t.best.Load() == nil || time.Since(t.lastRoundStart.Load()) >= t.options.interval || t.applyNetwork() {
		t.request()
	}
	for {
		select {
		case <-t.closeCh:
			return
		case <-ticker.C:
		}
		if time.Since(t.lastActive.Load()) > t.options.idleTimeout {
			t.stopTicker(ticker)
			return
		}
		t.request()
	}
}

func (t *Tester) stopTicker(ticker *time.Ticker) {
	t.access.Lock()
	defer t.access.Unlock()
	if t.ticker == ticker {
		t.ticker.Stop()
		t.ticker = nil
		t.unregisterPauseHook()
	}
	t.active.Store(false)
}

func (t *Tester) unregisterPauseHook() {
	if t.pauseHook != nil && t.pause != nil {
		t.pause.UnregisterCallback(t.pauseHook)
	}
	t.pauseHook = nil
}

// request schedules a round. Every round after the first is kept retestGap away
// from the start of the previous one; requests inside the gap share one timer,
// so they cannot pile up into back-to-back rounds.
func (t *Tester) request() {
	if t.closed.Load() || t.paused() {
		return
	}
	t.roundAccess.Lock()
	if t.running || t.retestTimer != nil {
		t.roundAccess.Unlock()
		return
	}
	if last := t.lastRoundStart.Load(); !last.IsZero() {
		if wait := t.options.retestGap - time.Since(last); wait > 0 {
			t.retestTimer = time.AfterFunc(wait, t.fireRetest)
			t.roundAccess.Unlock()
			return
		}
	}
	t.roundAccess.Unlock()
	t.start()
}

func (t *Tester) fireRetest() {
	t.roundAccess.Lock()
	t.retestTimer = nil
	t.roundAccess.Unlock()
	t.start()
}

// start launches a round loop unless one is running.
func (t *Tester) start() {
	if t.closed.Load() || t.paused() {
		return
	}
	t.roundAccess.Lock()
	running := t.running
	if !running {
		t.running = true
		t.pending = false
	}
	t.roundAccess.Unlock()
	if !running {
		go t.runLoop()
	}
}

func (t *Tester) runLoop() {
	for {
		t.runRound()
		t.roundAccess.Lock()
		again := t.pending
		t.pending = false
		if !again {
			t.running = false
		}
		t.roundAccess.Unlock()
		if !again {
			break
		}
	}
	// A round that reached nothing is retried once the gap is over, but only
	// while the outbound is in use with automatic tests on; a connection or
	// Refresh() resumes otherwise.
	if t.retry.Swap(false) && t.autoRefresh() && t.active.Load() && t.best.Load() == nil {
		t.request()
	}
	t.notify()
}

// invalidate cancels the round in flight, if any, and makes a new one follow it.
func (t *Tester) invalidate() {
	t.generation.Add(1)
	t.stale.Store(true)
	t.roundAccess.Lock()
	t.pending = true
	t.cancelRound()
	t.roundAccess.Unlock()
}

func (t *Tester) cancelRound() {
	if t.roundCancel != nil {
		t.roundCancel()
		t.roundCancel = nil
	}
}

func (t *Tester) paused() bool {
	return t.pause != nil && t.pause.IsPaused()
}

// runRound runs one speed test.
func (t *Tester) runRound() {
	if t.closed.Load() || t.paused() {
		return
	}
	ctx, cancel := context.WithCancel(t.ctx)
	t.roundAccess.Lock()
	t.roundCancel = cancel
	t.roundAccess.Unlock()
	generation := t.generation.Load()
	start := time.Now()
	t.lastRoundStart.Store(start)
	t.notify()
	t.applyNetwork()
	t.run(ctx, generation, start)
	cancel()
	t.roundAccess.Lock()
	t.roundCancel = nil
	// However the round ended (finished, cancelled by a network change, Close),
	// its progress does not outlive it.
	t.progressStage = ""
	t.roundAccess.Unlock()
}

func (t *Tester) run(ctx context.Context, generation uint64, start time.Time) {
	// The round describes the network it began on: the device may have moved
	// to another one while it ran, which is then an interface update's to sort
	// out, not this round's.
	network := t.currentNetwork()
	candidates, err := expandPrefixes(t.prefixes, rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64())))
	if err != nil {
		t.logger.Error(err)
		return
	}
	t.logger.Debug("speed test started: ", len(candidates), " candidates")
	total := len(candidates)
	t.stageProgress(adapter.CloudflareBestStageLatency, total, 1)
	pinged := tcpPing(ctx, t.dialer, candidates, latencyOptions{
		threads:     t.options.threads,
		pingTimes:   t.options.pingTimes,
		maxDelay:    t.options.maxDelay,
		minDelay:    t.options.minDelay,
		maxLossRate: t.options.maxLossRate,
		progress: func(done int) {
			// One line per tenth entered, for every tenth between the previous
			// count and this one.
			t.completeProgress(done, func(previous, done int) {
				for d := previous + 1; d <= done; d++ {
					if _, entered := progressStep(d, total); entered {
						t.logger.Info("latency test ", progressPercent(d, total), "% ", progressBar(d, total), " ", d, "/", total,
							" in ", time.Since(start).Round(time.Second))
					}
				}
			})
		},
	})
	if ctx.Err() != nil {
		t.logger.Debug("speed test cancelled")
		return
	}
	t.logger.Info("latency test finished in ", time.Since(start).Round(time.Second), ": ",
		len(pinged), " of ", total, " candidates passed")
	if len(pinged) == 0 {
		t.lastError.Store("no reachable ip")
		t.logger.Warn("no reachable ip among ", len(candidates), " candidates")
		if t.best.Load() == nil {
			t.retry.Store(true)
		}
		return
	}
	ranked := make([]rankEntry, len(pinged))
	for i, ping := range pinged {
		ranked[i] = rankEntry{addr: ping.addr, delay: ping.delay()}
	}
	if !t.options.downloadDisabled {
		ranked = t.download(ctx, ranked)
		if ctx.Err() != nil {
			t.logger.Debug("speed test cancelled")
			return
		}
		if len(ranked) == 0 {
			// Nothing passed the download test: keep whatever is selected, or
			// stay on the original destinations and try again after the gap.
			t.lastError.Store("no download test passed")
			if t.best.Load() == nil {
				t.retry.Store(true)
			}
			return
		}
	}
	if len(ranked) == 0 {
		return
	}
	best := &Selection{Addr: ranked[0].addr, Delay: ranked[0].delay, Speed: ranked[0].speed, Colo: ranked[0].colo, Network: network}
	if !t.publish(best, generation) {
		t.logger.Debug("network changed during the speed test, result discarded")
		return
	}
	t.logger.Info("selected ", best.Addr, " (delay ", best.Delay.Round(time.Microsecond), ", ",
		describeSpeed(best.Speed), ", colo ", describeColo(best.Colo), ", ", len(candidates), " candidates in ", time.Since(start).Round(time.Second), ")",
		describeNetwork(best.Network))
	for _, entry := range ranked[:min(10, len(ranked))] {
		t.logger.Debug("  ", entry.addr, " delay ", entry.delay.Round(time.Microsecond), " ", describeSpeed(entry.speed), " colo ", describeColo(entry.colo))
	}
}

// download tests the lowest-latency candidates one after another, as
// CloudflareSpeedTest does, download_count of them at a time, and returns those
// reaching min_speed sorted by speed (descending).
//
// A candidate that fails the test is never selected: on some networks an edge
// accepts the TCP connection and then passes no data, which the latency stage
// cannot tell from a working one. If nothing passes in the first batch, one
// more batch is tried; if nothing passes there either, the round has no result.
func (t *Tester) download(ctx context.Context, ranked []rankEntry) []rankEntry {
	if t.options.downloadCount < 1 {
		return ranked
	}
	downloadOptions := downloadOptions{
		url:      t.options.downloadURL,
		time:     t.options.downloadTime,
		rootPool: t.rootPool,
		timeFunc: ntp.TimeFuncFromContext(ctx),
	}
	if downloadOptions.rootPool == nil {
		downloadOptions.rootPool = adapter.RootPoolFromContext(ctx)
	}
	tested := min(len(ranked), 2*t.options.downloadCount)
	for start, attempt := 0, 1; start < tested; start, attempt = start+t.options.downloadCount, attempt+1 {
		batch := ranked[start:min(start+t.options.downloadCount, tested)]
		if attempt > 1 {
			t.logger.Info("no download test passed in the first batch, trying the next ", len(batch))
		}
		t.stageProgress(adapter.CloudflareBestStageDownload, len(batch), attempt)
		passed := t.downloadBatch(ctx, batch, downloadOptions)
		if len(passed) > 0 {
			return passed
		}
		if ctx.Err() != nil {
			return nil
		}
	}
	t.logger.Warn("no download test passed among ", tested, " candidates, keeping the previous selection")
	return nil
}

func (t *Tester) downloadBatch(ctx context.Context, batch []rankEntry, options downloadOptions) []rankEntry {
	var passed []rankEntry
	for i := range batch {
		if ctx.Err() != nil {
			return nil
		}
		result, err := downloadTest(ctx, t.dialer, batch[i].addr, options)
		done := i + 1
		t.completeProgress(done, nil)
		progress := F.ToString("download test ", done, "/", len(batch), " ", progressBar(done, len(batch)), " ", batch[i].addr)
		if err != nil {
			t.logger.Debug("download test failed for ", batch[i].addr, ": ", err)
			t.logger.Info(progress, " failed: ", describeFailure(err))
			continue
		}
		if result.speed < t.options.minSpeed {
			t.logger.Debug("download test for ", batch[i].addr, " is below min_speed: ", describeSpeed(result.speed))
			t.logger.Info(progress, " ", describeSpeed(result.speed), " below min_speed ", fmt.Sprintf("%.2f", t.options.minSpeed))
			continue
		}
		t.logger.Info(progress, " ", describeSpeed(result.speed), " colo ", describeColo(result.colo))
		batch[i].speed = result.speed
		batch[i].colo = result.colo
		passed = append(passed, batch[i])
	}
	slices.SortStableFunc(passed, func(a, b rankEntry) int {
		return cmp.Compare(b.speed, a.speed)
	})
	return passed
}

// publish makes best the best IP, saves it for the next start and, when it was
// measured on a network, for that network, and tells the apps. It reports false
// when the network changed while the round ran: the result describes the old
// one.
func (t *Tester) publish(best *Selection, generation uint64) bool {
	if t.closed.Load() {
		return false
	}
	best.At = time.Now()
	t.storeAccess.Lock()
	// Checked here, under the lock: the network change has switched the best IP
	// to the new Wi-Fi's own, which the old one's result must not overwrite.
	if t.generation.Load() != generation {
		t.storeAccess.Unlock()
		return false
	}
	t.best.Store(best)
	var err error
	if t.store != nil {
		record := best.Record()
		if best.Network != "" {
			err = t.store.StoreCloudflareBest(networkStoreKey(best.Network), record)
		}
		if err == nil {
			err = t.store.StoreCloudflareBest(storeKey, record)
		}
	}
	t.storeAccess.Unlock()
	if err != nil {
		t.logger.Warn("save best ip: ", err)
	}
	t.lastError.Store("")
	t.notify()
	return true
}

// networkName is the network of a line: "wifi <bssid>" or "mobile data".
func networkName(network string) string {
	if network == cellularNetwork {
		return "mobile data"
	}
	return "wifi " + network
}

// describeNetwork is ` on <network>` for a line, nothing when there was none.
func describeNetwork(network string) string {
	if network == "" {
		return ""
	}
	return " on " + networkName(network)
}

func describeSpeed(speed float64) string {
	if speed == 0 {
		return "latency only"
	}
	return fmt.Sprintf("%.2f MB/s", speed)
}

func describeColo(colo string) string {
	if colo == "" {
		return "N/A"
	}
	return colo
}
