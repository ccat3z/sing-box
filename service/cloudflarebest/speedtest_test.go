package cloudflarebest

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	M "github.com/sagernet/sing/common/metadata"

	"github.com/stretchr/testify/require"
)

func testCandidates() []netip.Addr {
	return []netip.Addr{testBest, testLossy, testDead}
}

func TestTCPPing(t *testing.T) {
	var lossyDials atomic.Int32
	dialer := &fakeDialer{dial: func(_ context.Context, destination M.Socksaddr) (net.Conn, error) {
		switch destination.Addr {
		case testDead:
			return nil, errors.New("unreachable")
		case testLossy:
			if lossyDials.Add(1) == 1 {
				return nil, errors.New("timeout")
			}
		}
		return pipeDial(context.Background(), destination)
	}}

	results := tcpPing(context.Background(), dialer, testCandidates(), latencyOptions{threads: 2, pingTimes: 4, maxLossRate: 1})
	require.Len(t, results, 2)
	// Zero loss ranks before a loss, whatever the delays are.
	require.Equal(t, testBest, results[0].addr)
	require.Equal(t, testLossy, results[1].addr)
	require.Equal(t, 4, results[1].sent)
	require.Equal(t, 3, results[1].received)
	require.InDelta(t, 0.25, results[1].lossRate(), 0.0001)
	require.Equal(t, 12, dialer.dialCount(), "every candidate is pinged ping_times times, the dead one included")

	for _, test := range []struct {
		name    string
		options latencyOptions
		kept    int
	}{
		{"loss", latencyOptions{threads: 2, pingTimes: 4, maxLossRate: 0.1}, 1},
		{"min delay", latencyOptions{threads: 2, pingTimes: 4, maxLossRate: 1, minDelay: time.Hour}, 0},
		{"max delay", latencyOptions{threads: 2, pingTimes: 4, maxLossRate: 1, maxDelay: 1}, 0},
		// A zero max_delay means no limit.
		{"no max delay", latencyOptions{threads: 2, pingTimes: 4, maxLossRate: 1}, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			lossyDials.Store(0)
			results := tcpPing(context.Background(), dialer, testCandidates(), test.options)
			require.Len(t, results, test.kept)
			if test.kept > 0 {
				require.Equal(t, testBest, results[0].addr)
			}
		})
	}
}

func TestTCPPingSortsByDelay(t *testing.T) {
	slow := netip.MustParseAddr("104.16.0.4")
	dialer := &fakeDialer{dial: func(_ context.Context, destination M.Socksaddr) (net.Conn, error) {
		if destination.Addr == slow {
			time.Sleep(20 * time.Millisecond)
		}
		return pipeDial(context.Background(), destination)
	}}
	results := tcpPing(context.Background(), dialer, []netip.Addr{slow, testBest}, latencyOptions{threads: 2, pingTimes: 3, maxLossRate: 1})
	require.Len(t, results, 2)
	require.Equal(t, testBest, results[0].addr)
	require.Equal(t, slow, results[1].addr)
	require.Greater(t, results[1].delay(), results[0].delay())
}

func TestTCPPingBoundsConcurrency(t *testing.T) {
	var inFlight, maxInFlight atomic.Int32
	dialer := &fakeDialer{dial: func(_ context.Context, destination M.Socksaddr) (net.Conn, error) {
		current := inFlight.Add(1)
		for {
			highest := maxInFlight.Load()
			if current <= highest || maxInFlight.CompareAndSwap(highest, current) {
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
		inFlight.Add(-1)
		return pipeDial(context.Background(), destination)
	}}
	candidates := make([]netip.Addr, 40)
	for i := range candidates {
		candidates[i] = netip.AddrFrom4([4]byte{104, 16, 0, byte(i + 1)})
	}
	require.Len(t, tcpPing(context.Background(), dialer, candidates, latencyOptions{threads: 4, pingTimes: 2, maxLossRate: 1}), 40)
	require.LessOrEqual(t, maxInFlight.Load(), int32(4))
	require.Equal(t, 80, dialer.dialCount())
}

func TestTCPPingCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	dialer := &fakeDialer{dial: pipeDial}
	require.Empty(t, tcpPing(ctx, dialer, testCandidates(), latencyOptions{threads: 2, pingTimes: 4, maxLossRate: 1}))
}

func streamHandler(header string) http.HandlerFunc {
	return func(writer http.ResponseWriter, _ *http.Request) {
		if header != "" {
			writer.Header().Set("cf-ray", header)
		}
		flusher := writer.(http.Flusher)
		chunk := make([]byte, 64<<10)
		for {
			if _, err := writer.Write(chunk); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// seenRequest is what one request of a download test carried.
type seenRequest struct {
	host       string
	serverName string
	referer    string
	userAgent  string
	path       string
}

// requestLog records the requests a test server got, from its handlers.
type requestLog struct {
	access   sync.Mutex
	requests []seenRequest
}

func (l *requestLog) record(request *http.Request) {
	l.access.Lock()
	defer l.access.Unlock()
	l.requests = append(l.requests, seenRequest{
		host:       request.Host,
		serverName: request.TLS.ServerName,
		referer:    request.Header.Get("Referer"),
		userAgent:  request.Header.Get("User-Agent"),
		path:       request.URL.Path,
	})
}

func (l *requestLog) all() []seenRequest {
	l.access.Lock()
	defer l.access.Unlock()
	return append([]seenRequest(nil), l.requests...)
}

func testDownloadOptions(tlsConfig *tls.Config) downloadOptions {
	return downloadOptions{
		url:      &url.URL{Scheme: "https", Host: "example.com", Path: "/__down"},
		time:     300 * time.Millisecond,
		rootPool: tlsConfig.RootCAs,
	}
}

func TestDownloadTest(t *testing.T) {
	t.Run("cut off by download_time", func(t *testing.T) {
		dial, tlsConfig := newTestTLSServer(t, streamHandler("7bd32409eda7b020-SJC"))
		start := time.Now()
		result, err := downloadTest(context.Background(), &fakeDialer{dial: dial}, testBest, testDownloadOptions(tlsConfig))
		require.NoError(t, err)
		require.Equal(t, testBest, result.addr)
		require.Equal(t, "SJC", result.colo)
		// A local stream is far faster than 1 MB/s, and the read stops at download_time.
		require.Greater(t, result.speed, 1.0)
		require.Less(t, time.Since(start), 3*time.Second)
	})

	t.Run("finite body", func(t *testing.T) {
		dial, tlsConfig := newTestTLSServer(t, func(writer http.ResponseWriter, _ *http.Request) {
			_, _ = writer.Write(make([]byte, 1<<20))
		})
		result, err := downloadTest(context.Background(), &fakeDialer{dial: dial}, testBest, testDownloadOptions(tlsConfig))
		require.NoError(t, err)
		require.Greater(t, result.speed, 0.0)
		require.Empty(t, result.colo)
	})

	t.Run("server error", func(t *testing.T) {
		dial, tlsConfig := newTestTLSServer(t, func(writer http.ResponseWriter, _ *http.Request) {
			http.Error(writer, "no", http.StatusInternalServerError)
		})
		result, err := downloadTest(context.Background(), &fakeDialer{dial: dial}, testBest, testDownloadOptions(tlsConfig))
		require.Nil(t, result)
		require.ErrorContains(t, err, "HTTP 500")
	})

	t.Run("empty body", func(t *testing.T) {
		dial, tlsConfig := newTestTLSServer(t, func(http.ResponseWriter, *http.Request) {})
		result, err := downloadTest(context.Background(), &fakeDialer{dial: dial}, testBest, testDownloadOptions(tlsConfig))
		require.Nil(t, result)
		require.ErrorContains(t, err, "empty response")
	})

	t.Run("untrusted certificate", func(t *testing.T) {
		dial, _ := newTestTLSServer(t, streamHandler(""))
		result, err := downloadTest(context.Background(), &fakeDialer{dial: dial}, testBest, downloadOptions{
			url:  &url.URL{Scheme: "https", Host: "example.com", Path: "/"},
			time: time.Second,
		})
		require.Nil(t, result)
		require.Error(t, err)
	})

	// The server's certificate covers example.com and *.example.com, and
	// nothing else.
	t.Run("follows a redirect", func(t *testing.T) {
		var log requestLog
		dial, tlsConfig := newTestTLSServer(t, func(writer http.ResponseWriter, request *http.Request) {
			log.record(request)
			switch request.URL.Path {
			case "/start":
				http.Redirect(writer, request, "/file", http.StatusFound)
			case "/file":
				streamHandler("7bd32409eda7b020-SJC")(writer, request)
			}
		})
		options := testDownloadOptions(tlsConfig)
		options.url.Path = "/start"
		dialer := &fakeDialer{dial: dial}
		result, err := downloadTest(context.Background(), dialer, testBest, options)
		require.NoError(t, err)
		require.Equal(t, "SJC", result.colo)
		require.Greater(t, result.speed, 1.0)
		require.Equal(t, 2, dialer.dialCount(), "one connection per hop")
		requests := log.all()
		require.Len(t, requests, 2)
		require.Equal(t, "/file", requests[1].path)
		require.Equal(t, "https://example.com/start", requests[1].referer)
		for _, seen := range requests {
			require.Equal(t, downloadUserAgent, seen.userAgent)
		}
	})

	t.Run("follows a redirect to another host through the same IP", func(t *testing.T) {
		var log requestLog
		dial, tlsConfig := newTestTLSServer(t, func(writer http.ResponseWriter, request *http.Request) {
			log.record(request)
			if request.URL.Path == "/url" {
				http.Redirect(writer, request, "https://other.example.com/file", http.StatusFound)
				return
			}
			streamHandler("")(writer, request)
		})
		options := testDownloadOptions(tlsConfig)
		options.url.Path = "/url"
		dialer := &fakeDialer{dial: dial}
		_, err := downloadTest(context.Background(), dialer, testBest, options)
		require.NoError(t, err)
		require.Equal(t, []M.Socksaddr{
			M.SocksaddrFrom(testBest, RewritePort),
			M.SocksaddrFrom(testBest, RewritePort),
		}, dialer.destinations())
		requests := log.all()
		require.Len(t, requests, 2)
		// The new name is what the edge is asked for and what the certificate
		// is checked against.
		require.Equal(t, "other.example.com", requests[1].host)
		require.Equal(t, "other.example.com", requests[1].serverName)
		require.Equal(t, "https://example.com/url", requests[1].referer)
	})

	t.Run("redirect to a host the certificate does not cover", func(t *testing.T) {
		dial, tlsConfig := newTestTLSServer(t, func(writer http.ResponseWriter, request *http.Request) {
			http.Redirect(writer, request, "https://target.test/file", http.StatusFound)
		})
		options := testDownloadOptions(tlsConfig)
		dialer := &fakeDialer{dial: dial}
		result, err := downloadTest(context.Background(), dialer, testBest, options)
		require.Nil(t, result)
		require.ErrorContains(t, err, "target.test")
		require.Equal(t, 2, dialer.dialCount())
	})

	for _, test := range []struct {
		name   string
		target string
	}{
		{"plain http", "http://example.com/file"},
		{"another port", "https://example.com:8443/file"},
	} {
		t.Run("refuses a redirect to "+test.name, func(t *testing.T) {
			var log requestLog
			dial, tlsConfig := newTestTLSServer(t, func(writer http.ResponseWriter, request *http.Request) {
				log.record(request)
				http.Redirect(writer, request, test.target, http.StatusFound)
			})
			options := testDownloadOptions(tlsConfig)
			dialer := &fakeDialer{dial: dial}
			result, err := downloadTest(context.Background(), dialer, testBest, options)
			require.Nil(t, result)
			require.ErrorContains(t, err, "is not an https URL on port 443")
			require.Equal(t, 1, dialer.dialCount(), "the target is never connected to")
			require.Len(t, log.all(), 1)
		})
	}

	t.Run("stops at a redirect loop", func(t *testing.T) {
		dial, tlsConfig := newTestTLSServer(t, func(writer http.ResponseWriter, request *http.Request) {
			http.Redirect(writer, request, "/loop", http.StatusFound)
		})
		options := testDownloadOptions(tlsConfig)
		dialer := &fakeDialer{dial: dial}
		result, err := downloadTest(context.Background(), dialer, testBest, options)
		require.Nil(t, result)
		require.ErrorContains(t, err, "stopped after 10 redirects")
		require.Equal(t, maxDownloadRedirects+1, dialer.dialCount())
	})

	t.Run("names the host that refused", func(t *testing.T) {
		refusing := func(writer http.ResponseWriter, _ *http.Request) {
			http.Error(writer, "reserved for Cloudflare's own services", http.StatusForbidden)
		}
		dial, tlsConfig := newTestTLSServer(t, refusing)
		options := testDownloadOptions(tlsConfig)
		dialer := &fakeDialer{dial: dial}
		result, err := downloadTest(context.Background(), dialer, testBest, options)
		require.Nil(t, result)
		require.ErrorContains(t, err, "HTTP 403 from example.com")

		dial, tlsConfig = newTestTLSServer(t, func(writer http.ResponseWriter, request *http.Request) {
			if request.URL.Path == "/url" {
				http.Redirect(writer, request, "https://other.example.com/file", http.StatusFound)
				return
			}
			refusing(writer, request)
		})
		options = testDownloadOptions(tlsConfig)
		options.url.Path = "/url"
		dialer = &fakeDialer{dial: dial}
		result, err = downloadTest(context.Background(), dialer, testBest, options)
		require.Nil(t, result)
		require.ErrorContains(t, err, "HTTP 403 from other.example.com")
		require.NotContains(t, err.Error(), "HTTP 403 from example.com")
	})
}

func TestCheckDownloadRedirect(t *testing.T) {
	request := func(target, referer string) *http.Request {
		request := &http.Request{URL: mustURL(t, target), Header: http.Header{}}
		request.Header.Set("Referer", referer)
		return request
	}
	firstHop := make([]*http.Request, 1)

	t.Run("from the default URL the target sees no redirector", func(t *testing.T) {
		request := request("https://speed.cloudflare.com/__down?bytes=1", defaultDownloadURL)
		require.NoError(t, checkDownloadRedirect(request, firstHop))
		require.Empty(t, request.Header.Get("Referer"))
	})

	t.Run("from a configured download_url the Referer stays", func(t *testing.T) {
		request := request("https://other.example.com/file", "https://example.com/url")
		require.NoError(t, checkDownloadRedirect(request, firstHop))
		require.Equal(t, "https://example.com/url", request.Header.Get("Referer"))
	})

	for _, test := range []struct {
		name   string
		target string
		via    []*http.Request
		err    string
	}{
		{"plain http", "http://example.com/file", firstHop, "is not an https URL on port 443"},
		{"another port", "https://example.com:8443/file", firstHop, "is not an https URL on port 443"},
		{"too many", "https://example.com/file", make([]*http.Request, maxDownloadRedirects+1), "stopped after 10 redirects"},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := checkDownloadRedirect(request(test.target, defaultDownloadURL), test.via)
			require.ErrorContains(t, err, test.err)
		})
	}

	t.Run("the error does not repeat the URL's credentials", func(t *testing.T) {
		err := checkDownloadRedirect(request("http://user:secret@example.com/file", ""), firstHop)
		require.Error(t, err)
		require.NotContains(t, err.Error(), "secret")
	})
}

func TestCheckDownloadURL(t *testing.T) {
	for _, rawURL := range []string{defaultDownloadURL, "https://speed.cloudflare.com/__down?bytes=1", "https://example.com:443/"} {
		_, err := checkDownloadURL(rawURL)
		require.NoError(t, err, rawURL)
	}
	for _, rawURL := range []string{"", "http://example.com/", "https://example.com:8443/", "https:///path", "example.com"} {
		_, err := checkDownloadURL(rawURL)
		require.Error(t, err, rawURL)
	}
}

func TestParseColo(t *testing.T) {
	require.Equal(t, "SJC", parseColo("7bd32409eda7b020-SJC"))
	// Only the trailing IATA code counts, so an uppercase hex id cannot be mistaken for one.
	require.Equal(t, "HKG", parseColo("7BD32409EDA7B020-HKG"))
	require.Empty(t, parseColo(""))
	require.Empty(t, parseColo("hkg"))
	require.Empty(t, parseColo("SJC"))
}
