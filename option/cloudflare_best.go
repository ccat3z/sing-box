package option

import "github.com/sagernet/sing/common/json/badoption"

// CloudflareBestServiceOptions configures the cloudflare-best speed test, the
// one every `cloudflare-best` outbound shares. The probes use its dial fields;
// with `detour` they are connections of that outbound instead. Where
// CloudflareSpeedTest has a flag for it, the field mirrors that flag
// (threads: -n, ping_times: -t,
// max_delay: -tl, min_delay: -tll, max_loss_rate: -tlr, download_disabled: -dd,
// download_url: -url, download_count: -dn, download_time: -dt, min_speed: -sl).
// The defaults are data-saving rather than CloudflareSpeedTest's own: this runs
// on phones.
type CloudflareBestServiceOptions struct {
	Ranges              badoption.Listable[string] `json:"ranges,omitempty"`
	Threads             int                        `json:"threads,omitempty"`
	PingTimes           int                        `json:"ping_times,omitempty"`
	MaxDelay            badoption.Duration         `json:"max_delay,omitempty"`
	MinDelay            badoption.Duration         `json:"min_delay,omitempty"`
	MaxLossRate         *float32                   `json:"max_loss_rate,omitempty"`
	DownloadDisabled    bool                       `json:"download_disabled,omitempty"`
	DownloadURL         string                     `json:"download_url,omitempty"`
	DownloadCount       int                        `json:"download_count,omitempty"`
	DownloadTime        badoption.Duration         `json:"download_time,omitempty"`
	MinSpeed            float64                    `json:"min_speed,omitempty"`
	Interval            badoption.Duration         `json:"interval,omitempty"`
	IdleTimeout         badoption.Duration         `json:"idle_timeout,omitempty"`
	AutoRefreshDisabled bool                       `json:"auto_refresh_disabled,omitempty"`
	DialerOptions
}

// CloudflareBestOutboundOptions has nothing specific: the speed test is the
// cloudflare-best service's, the dial fields are for the outbound's own
// connections.
type CloudflareBestOutboundOptions struct {
	DialerOptions
}
