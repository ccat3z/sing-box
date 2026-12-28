package adapter

import (
	"net/netip"
	"time"
)

// CloudflareBestSelection is the best IP of a cloudflare-best speed test round:
// what the outbound keeps across restarts and what it reports as its status.
// Network is the network the round ran on, the name the speed test keys its
// saved results by: the BSSID of the Wi-Fi, "cellular" on mobile data, empty
// when the box cannot tell. The speed test keeps one selection per network.
type CloudflareBestSelection struct {
	Addr    netip.Addr    `json:"addr"`
	Delay   time.Duration `json:"delay"`
	Speed   float64       `json:"speed"`
	Colo    string        `json:"colo"`
	Time    time.Time     `json:"time"`
	Network string        `json:"network,omitempty"`
}

// The stages of a speed test round, as CloudflareBestProgress.Stage names them.
const (
	CloudflareBestStageLatency  = "latency"
	CloudflareBestStageDownload = "download"
)

// CloudflareBestProgress is where the round in flight is: Completed of Total
// items of Stage. For the download stage Total is the batch being tested and
// Attempt is its number, from 1 (the latency stage reports 1 too).
type CloudflareBestProgress struct {
	Stage     string
	Completed int
	Total     int
	Attempt   int
}

// CloudflareBestStatus is what a cloudflare-best outbound reports to the apps.
type CloudflareBestStatus struct {
	Tag            string
	Testing        bool
	Selection      *CloudflareBestSelection
	RoundStartedAt time.Time
	AutoRefresh    bool
	LastError      string
	// Progress is nil outside a round, and until its first stage begins.
	Progress *CloudflareBestProgress
}

// CloudflareBestStore keeps the best IP across restarts. It is the part of
// CacheFile the cloudflare-best service depends on. There is no delete: the
// best IP is only ever replaced by a later round.
type CloudflareBestStore interface {
	LoadCloudflareBest(tag string) *CloudflareBestSelection
	StoreCloudflareBest(tag string, selection *CloudflareBestSelection) error
}

// CloudflareBestController is a cloudflare-best outbound as the daemon drives
// it: Status never blocks, Refresh starts the shared speed test's round and
// returns at once, false when the request was ignored (a round is already
// running, or the service is not running), and Stop cancels the round in
// flight without changing what is selected, false when none is running.
type CloudflareBestController interface {
	Outbound
	Status() CloudflareBestStatus
	Refresh() bool
	Stop() bool
}
