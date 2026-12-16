package cloudflarebest

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	C "github.com/sagernet/sing-box/constant"
	E "github.com/sagernet/sing/common/exceptions"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

// RewritePort is the port the speed test measures and the only port whose
// connections the cloudflare-best outbounds redirect to the best IP.
const RewritePort = 443

// CloudflareSpeedTest's tcpConnectTimeout: one TCP connect gets one second.
const pingTimeout = time.Second

const megabyte = 1024 * 1024

// downloadUserAgent is what CloudflareSpeedTest sends on its download test, so
// the edge scores the probe the way it scores CloudflareSpeedTest's. The default
// URL's redirector insists on it: the same request with another agent gets a 403.
const downloadUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_12_6) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/98.0.4758.80 Safari/537.36"

// maxDownloadRedirects is how many redirects the download test follows, like
// CloudflareSpeedTest, which refuses the eleventh.
const maxDownloadRedirects = 10

// coloPattern matches the IATA code at the end of a cf-ray header
// (7bd32409eda7b020-SJC).
var coloPattern = regexp.MustCompile(`-([A-Z]{3})$`)

type pingResult struct {
	addr      netip.Addr
	sent      int
	received  int
	totalTime time.Duration
}

func (r *pingResult) delay() time.Duration {
	if r.received == 0 {
		return 0
	}
	return r.totalTime / time.Duration(r.received)
}

func (r *pingResult) lossRate() float64 {
	if r.sent == 0 {
		return 0
	}
	return float64(r.sent-r.received) / float64(r.sent)
}

type latencyOptions struct {
	threads     int
	pingTimes   int
	maxDelay    time.Duration
	minDelay    time.Duration
	maxLossRate float32
	// progress, when set, is called once per finished candidate with how many
	// are finished so far, failures included. It is called concurrently by the
	// workers: every value from 1 to len(candidates) exactly once, in no order,
	// and never after tcpPing returns.
	progress func(done int)
}

// tcpPing is CloudflareSpeedTest's latency stage: every candidate is TCP-connected
// pingTimes times by a fixed pool of workers. It returns the reachable candidates
// that pass the delay and loss filters, sorted by loss rate and then by average
// delay. A cancelled context cuts it short; the caller discards the result then.
func tcpPing(ctx context.Context, dialer N.Dialer, candidates []netip.Addr, options latencyOptions) []*pingResult {
	results := make([]*pingResult, len(candidates))
	var next atomic.Uint64
	var done atomic.Uint64
	var wg sync.WaitGroup
	for range min(options.threads, len(candidates)) {
		wg.Go(func() {
			for {
				index := int(next.Add(1)) - 1
				if index >= len(candidates) || ctx.Err() != nil {
					return
				}
				results[index] = pingAddr(ctx, dialer, candidates[index], options)
				if options.progress != nil {
					options.progress(int(done.Add(1)))
				}
			}
		})
	}
	wg.Wait()
	alive := make([]*pingResult, 0, len(results))
	for _, result := range results {
		if result == nil || result.received == 0 {
			continue
		}
		if options.maxDelay > 0 && result.delay() > options.maxDelay || result.delay() < options.minDelay || result.lossRate() > float64(options.maxLossRate) {
			continue
		}
		alive = append(alive, result)
	}
	slices.SortStableFunc(alive, func(a, b *pingResult) int {
		if c := cmp.Compare(a.lossRate(), b.lossRate()); c != 0 {
			return c
		}
		return cmp.Compare(a.delay(), b.delay())
	})
	return alive
}

// handshakeByte is the first byte of a TLS record header. A probe that has to
// write to connect sends it: the edge then sees a truncated record and drops
// the connection when the probe closes it.
var handshakeByte = []byte{0x16}

func pingAddr(ctx context.Context, dialer N.Dialer, addr netip.Addr, options latencyOptions) *pingResult {
	result := &pingResult{addr: addr, sent: options.pingTimes}
	for range options.pingTimes {
		pingCtx, cancel := context.WithTimeout(ctx, pingTimeout)
		start := time.Now()
		conn, err := dialer.DialContext(pingCtx, N.NetworkTCP, M.SocksaddrFrom(addr, RewritePort))
		if err == nil && N.NeedHandshakeForWrite(conn) {
			// The outbound only connects on the first write (multiplexed
			// streams, early data, TCP Fast Open): make it connect now, so the
			// delay is the real one instead of zero.
			_, err = conn.Write(handshakeByte)
		}
		cancel()
		if conn != nil {
			conn.Close()
		}
		if err == nil {
			result.received++
			result.totalTime += time.Since(start)
		}
		if ctx.Err() != nil {
			break
		}
	}
	return result
}

type downloadResult struct {
	addr  netip.Addr
	speed float64
	colo  string
}

type downloadOptions struct {
	url      *url.URL
	time     time.Duration
	rootPool *x509.CertPool
	timeFunc func() time.Time
}

// downloadTest is CloudflareSpeedTest's download stage for one IP: a GET whose
// TCP connections all go to addr while SNI and Host stay each request's, read
// for at most options.time. Redirects are followed the way CloudflareSpeedTest
// follows them, up to maxDownloadRedirects and through addr every time. The
// clock runs from the first body byte. A redirect to anything but HTTPS on port
// 443, a final non-200 response or an empty body is an error. Connecting and
// waiting for the response headers share two connect timeouts over the whole
// chain: an edge that accepts TCP but never finishes the handshake (a
// blackholed SNI) must not hold the round for long.
func downloadTest(ctx context.Context, dialer N.Dialer, addr netip.Addr, options downloadOptions) (*downloadResult, error) {
	ctx, cancel := context.WithTimeout(ctx, options.time+2*C.TCPConnectTimeout)
	defer cancel()
	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network string, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, network, M.SocksaddrFrom(addr, RewritePort))
			},
			TLSClientConfig: &tls.Config{
				RootCAs:    options.rootPool,
				Time:       options.timeFunc,
				MinVersion: tls.VersionTLS12,
				NextProtos: []string{"http/1.1"},
			},
			DisableCompression:    true,
			DisableKeepAlives:     true,
			TLSHandshakeTimeout:   C.TCPConnectTimeout,
			ResponseHeaderTimeout: C.TCPConnectTimeout,
		},
		CheckRedirect: checkDownloadRedirect,
	}
	defer client.CloseIdleConnections()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, options.url.String(), nil)
	if err != nil {
		return nil, E.Cause(err, "create download request")
	}
	request.Header.Set("User-Agent", downloadUserAgent)
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, E.New("HTTP ", response.StatusCode, " from ", response.Request.URL.Host)
	}
	result := &downloadResult{addr: addr, colo: parseColo(response.Header.Get("cf-ray"))}
	deadline := time.AfterFunc(options.time, func() {
		response.Body.Close()
	})
	defer deadline.Stop()
	buffer := make([]byte, 32<<10)
	var (
		total int64
		start time.Time
	)
	for {
		n, err := response.Body.Read(buffer)
		if n > 0 {
			if start.IsZero() {
				start = time.Now()
			}
			total += int64(n)
		}
		if err != nil {
			break
		}
	}
	elapsed := time.Since(start)
	if total == 0 || elapsed <= 0 {
		return nil, E.New("empty response")
	}
	result.speed = float64(total) / elapsed.Seconds() / megabyte
	return result, nil
}

// parseColo takes the IATA code out of a cf-ray header (7bd32409eda7b020-SJC).
func parseColo(cfRay string) string {
	if match := coloPattern.FindStringSubmatch(cfRay); match != nil {
		return match[1]
	}
	return ""
}

// downloadable reports whether the download test can fetch URL: the TCP
// connection always goes to addr:443, so it has to be plain HTTPS on that port.
func downloadable(URL *url.URL) bool {
	return URL.Scheme == "https" && URL.Hostname() != "" && (URL.Port() == "" || URL.Port() == "443")
}

// checkDownloadRedirect is what the download test does with a redirect, as
// CloudflareSpeedTest does: at most maxDownloadRedirects, a target that has to
// be downloadable like download_url, and no Referer on the way from the default
// URL, so the target does not see the redirector. Go has already copied the
// other headers and set the Referer to the previous URL when it calls this.
func checkDownloadRedirect(request *http.Request, via []*http.Request) error {
	if len(via) > maxDownloadRedirects {
		return E.New("stopped after ", maxDownloadRedirects, " redirects")
	}
	if !downloadable(request.URL) {
		return E.New("redirect to ", request.URL.Redacted(), " is not an https URL on port 443")
	}
	if request.Header.Get("Referer") == defaultDownloadURL {
		request.Header.Del("Referer")
	}
	return nil
}

// checkDownloadURL rejects URLs the test cannot honor: the TCP connection always
// goes to addr:443, so the URL has to be plain HTTPS on that port.
func checkDownloadURL(rawURL string) (*url.URL, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return nil, E.Cause(err, "invalid download_url")
	}
	if !downloadable(parsed) {
		return nil, E.New("download_url must be an https URL on port 443")
	}
	return parsed, nil
}
