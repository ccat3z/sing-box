package cloudflarebest

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/log"
	M "github.com/sagernet/sing/common/metadata"

	"github.com/stretchr/testify/require"
)

func TestTCPPingReportsProgress(t *testing.T) {
	candidates := func() []netip.Addr {
		var addresses []netip.Addr
		for i := range 40 {
			addresses = append(addresses, netip.AddrFrom4([4]byte{104, 16, 0, byte(i + 1)}))
		}
		return addresses
	}()

	var access sync.Mutex
	var reported []int
	results := tcpPing(context.Background(), &fakeDialer{}, candidates, latencyOptions{
		threads:     4,
		pingTimes:   2,
		maxLossRate: 1,
		progress: func(done int) {
			access.Lock()
			reported = append(reported, done)
			access.Unlock()
		},
	})

	require.Len(t, results, len(candidates))
	access.Lock()
	defer access.Unlock()
	// Every value once, whatever the order the workers finish in.
	seen := make(map[int]int)
	for _, done := range reported {
		seen[done]++
	}
	require.Len(t, reported, len(candidates))
	for done := range candidates {
		require.Equal(t, 1, seen[done+1], "done = %d", done+1)
	}
}

func hangingDial(ctx context.Context, _ M.Socksaddr) (net.Conn, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func requireNoProgressOutsideARound(t *testing.T, tester *Tester) {
	t.Helper()
	for range 100 {
		status := tester.Status()
		if !status.Testing {
			require.Nil(t, status.Progress, "a round that is not running reports no progress")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestTesterProgressLatencyStage(t *testing.T) {
	options := testTesterOptions()
	options.threads = 1
	lines := []string{
		"104.16.0.0/24", "104.16.1.0/24", "104.16.2.0/24", "104.16.3.0/24",
		"104.16.4.0/24", "104.16.5.0/24", "104.16.6.0/24", "104.16.7.0/24",
	}
	tester := newTestTester(t, &fakeDialer{dial: hangingDial}, options, lines...)
	require.Nil(t, tester.Status().Progress, "nothing is reported before the first round")

	tester.Start()
	// The single worker hangs on its first ping, so nothing is done yet.
	var started time.Time
	require.Eventually(t, func() bool {
		status := tester.Status()
		if status.Progress == nil {
			return false
		}
		started = status.RoundStartedAt
		return status.Progress.Stage == adapter.CloudflareBestStageLatency
	}, 5*time.Second, 5*time.Millisecond)
	require.False(t, started.IsZero())
	progress := tester.Status().Progress
	require.Equal(t, &adapter.CloudflareBestProgress{Stage: adapter.CloudflareBestStageLatency, Attempt: 1, Total: 8}, progress)

	requireNoProgressOutsideARound(t, tester)

	tester.Close()
	require.Eventually(t, func() bool {
		status := tester.Status()
		return !status.Testing && status.Progress == nil
	}, 5*time.Second, 5*time.Millisecond, "the progress does not outlive the round")
}

func TestTesterProgressDownloadStage(t *testing.T) {
	streamDial, tlsConfig := newTestTLSServer(t, streamHandler("7bd32409eda7b020-SJC"))
	dialer := &fakeDialer{dial: streamDial}
	options := testTesterOptions()
	options.downloadDisabled = false
	options.downloadURL = &url.URL{Scheme: "https", Host: "example.com", Path: "/"}
	options.downloadCount = 2
	// Long enough to be seen between the two candidates.
	options.downloadTime = 300 * time.Millisecond
	tester := newTestTester(t, dialer, options, "104.16.0.1/32", "104.16.0.2/32")
	tester.rootPool = tlsConfig.RootCAs
	tester.Start()

	// One of the two is done while the other is still downloading.
	require.Eventually(t, func() bool {
		status := tester.Status()
		return status.Progress != nil && status.Progress.Stage == adapter.CloudflareBestStageDownload &&
			status.Progress.Completed == 1
	}, 5*time.Second, 5*time.Millisecond, "the download stage counts its candidates one by one")
	progress := tester.Status().Progress
	require.Equal(t, adapter.CloudflareBestStageDownload, progress.Stage)
	require.Equal(t, 2, progress.Total)
	require.Equal(t, 1, progress.Attempt)

	require.Eventually(t, func() bool {
		status := tester.Status()
		return !status.Testing && status.Progress == nil && status.Selection != nil
	}, 5*time.Second, 5*time.Millisecond, "after the round the progress is gone and the result is there")
}

func TestTesterProgressSecondBatch(t *testing.T) {
	refusedDial, _ := newTestTLSServer(t, func(writer http.ResponseWriter, _ *http.Request) {
		http.Error(writer, "no", http.StatusInternalServerError)
	})
	streamDial, tlsConfig := newTestTLSServer(t, streamHandler("7bd32409eda7b020-SJC"))
	// The first two answer at once and are refused; the other two take 20 ms
	// to answer, so they rank lower in the latency stage.
	dialer := &fakeDialer{dial: func(ctx context.Context, destination M.Socksaddr) (net.Conn, error) {
		if destination.Addr.String() == "104.16.0.1" || destination.Addr.String() == "104.16.0.2" {
			return refusedDial(ctx, destination)
		}
		time.Sleep(20 * time.Millisecond)
		return streamDial(ctx, destination)
	}}
	options := testTesterOptions()
	options.downloadDisabled = false
	options.downloadURL = &url.URL{Scheme: "https", Host: "example.com", Path: "/"}
	options.downloadCount = 2
	options.downloadTime = 200 * time.Millisecond
	tester := newTestTester(t, dialer, options, "104.16.0.1/32", "104.16.0.2/32", "104.16.0.3/32", "104.16.0.4/32")
	tester.rootPool = tlsConfig.RootCAs
	tester.Start()

	require.Eventually(t, func() bool {
		status := tester.Status()
		return status.Progress != nil && status.Progress.Stage == adapter.CloudflareBestStageDownload && status.Progress.Attempt == 2
	}, 5*time.Second, 2*time.Millisecond, "the second batch is a new stage run")
	require.Equal(t, 2, tester.Status().Progress.Total)

	require.Eventually(t, func() bool {
		status := tester.Status()
		return !status.Testing && status.Selection != nil
	}, 5*time.Second, 5*time.Millisecond)
	require.Greater(t, tester.Best().Speed, 0.0)
}

func TestTesterProgressClearedByCancel(t *testing.T) {
	options := testTesterOptions()
	options.threads = 1
	tester := newTestTester(t, &fakeDialer{dial: hangingDial}, options, testBlocks...)
	tester.Start()
	require.Eventually(t, func() bool { return tester.Status().Progress != nil }, 5*time.Second, 5*time.Millisecond)
	first := tester.Status().RoundStartedAt

	// A network change cancels the round; the loop re-runs it at once, from the
	// start of the latency stage.
	tester.InterfaceUpdated()
	require.Eventually(t, func() bool {
		status := tester.Status()
		return status.Testing && status.Progress != nil && !status.RoundStartedAt.Equal(first)
	}, 5*time.Second, 5*time.Millisecond, "the re-run is a fresh round with fresh progress")
	require.Equal(t, &adapter.CloudflareBestProgress{Stage: adapter.CloudflareBestStageLatency, Total: 3, Attempt: 1}, tester.Status().Progress)

	tester.Close()
	require.Eventually(t, func() bool {
		status := tester.Status()
		return !status.Testing && status.Progress == nil
	}, 5*time.Second, 5*time.Millisecond)
}

// recordingLogger keeps the info lines a test wants to read back.
type recordingLogger struct {
	log.ContextLogger
	access sync.Mutex
	infos  []string
}

func (l *recordingLogger) Info(args ...any) {
	l.access.Lock()
	defer l.access.Unlock()
	l.infos = append(l.infos, fmt.Sprint(args...))
}

func (l *recordingLogger) infoLines() []string {
	l.access.Lock()
	defer l.access.Unlock()
	return append([]string(nil), l.infos...)
}

var latencyLinePattern = regexp.MustCompile(`^latency test ([0-9]+)% \[[█░]+\] ([0-9]+)/([0-9]+) in `)

// The latency workers finish out of order; the progress lines must not say so.
func TestTesterProgressLinesAreOrdered(t *testing.T) {
	var lines []string
	for i := range 40 {
		lines = append(lines, "104.16."+strconv.Itoa(i)+".0/24")
	}
	for range 8 {
		options := testTesterOptions()
		options.threads = 32
		options.pingTimes = 1
		tester := newTestTester(t, &fakeDialer{}, options, lines...)
		recorder := &recordingLogger{ContextLogger: testLogger()}
		tester.logger = recorder
		tester.Start()
		require.Eventually(t, func() bool { return !tester.Status().Testing }, 5*time.Second, 5*time.Millisecond)

		var percents, dones []int
		for _, line := range recorder.infoLines() {
			match := latencyLinePattern.FindStringSubmatch(line)
			if match == nil {
				continue
			}
			percent, _ := strconv.Atoi(match[1])
			done, _ := strconv.Atoi(match[2])
			total, _ := strconv.Atoi(match[3])
			require.Equal(t, 40, total)
			percents = append(percents, percent)
			dones = append(dones, done)
		}
		require.Equal(t, []int{10, 20, 30, 40, 50, 60, 70, 80, 90, 100}, percents)
		for i, done := range dones {
			if i > 0 {
				require.Greater(t, done, dones[i-1], "the lines follow the finished count, in order")
			}
		}
		require.Equal(t, 40, dones[len(dones)-1])
	}
}

func TestProgressHelpers(t *testing.T) {
	// The default candidates: one line per tenth, at the first done of each.
	var steps []int
	var firstDone []int
	for done := range 5955 {
		if step, entered := progressStep(done+1, 5955); entered {
			steps = append(steps, step)
			firstDone = append(firstDone, done+1)
		}
	}
	require.Equal(t, []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, steps)
	require.Equal(t, []int{596, 1191, 1787, 2382, 2978, 3573, 4169, 4764, 5360, 5955}, firstDone)
	// Fewer items than cells: every item moves the bar, so each is reported.
	steps = nil
	for done := range 4 {
		if step, entered := progressStep(done+1, 4); entered {
			steps = append(steps, step)
		}
	}
	require.Equal(t, []int{2, 5, 7, 10}, steps)
	_, entered := progressStep(1, 0)
	require.False(t, entered)
	_, entered = progressStep(0, 5)
	require.False(t, entered)

	// The percentage is the real one, only the bar is rounded down.
	require.Equal(t, 10, progressPercent(596, 5955))
	require.Equal(t, 100, progressPercent(5955, 5955))
	require.Equal(t, 25, progressPercent(1, 4))
	require.Equal(t, 0, progressPercent(3, 0))

	require.Equal(t, "[░░░░░░░░░░]", progressBar(0, 5))
	require.Equal(t, "[██░░░░░░░░]", progressBar(1, 5))
	require.Equal(t, "[██████████]", progressBar(5, 5))
	require.Equal(t, "[███████░░░]", progressBar(7, 10))

	require.Equal(t, "inner", describeFailure(fmt.Errorf("outer: %w", errors.New("inner"))))
	plain := errors.New("plain")
	require.Equal(t, "plain", describeFailure(plain))
}
