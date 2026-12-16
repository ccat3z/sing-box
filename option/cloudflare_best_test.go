package option

import (
	"testing"
	"time"

	"github.com/sagernet/sing/common/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func decodeCloudflareBestService(t *testing.T, raw string) (CloudflareBestServiceOptions, error) {
	t.Helper()
	var options CloudflareBestServiceOptions
	err := json.Unmarshal([]byte(raw), &options)
	return options, err
}

func TestCloudflareBestServiceOptionsDecode(t *testing.T) {
	options, err := decodeCloudflareBestService(t, `{}`)
	require.NoError(t, err)
	assert.Empty(t, options.Ranges)
	assert.Nil(t, options.MaxLossRate, "absent means the default, which is not 0")
	assert.Zero(t, options.Interval)

	// ranges is a single string or an array.
	options, err = decodeCloudflareBestService(t, `{"ranges": "104.16.0.0/12"}`)
	require.NoError(t, err)
	require.Len(t, options.Ranges, 1)
	assert.Equal(t, "104.16.0.0/12", options.Ranges[0])

	options, err = decodeCloudflareBestService(t, `{
		"ranges": ["104.16.0.0/12", "2606:4700::/32"],
		"threads": 100,
		"ping_times": 4,
		"max_delay": "200ms",
		"min_delay": "40ms",
		"max_loss_rate": 0,
		"download_url": "https://speed.cloudflare.com/__down?bytes=10485760",
		"download_count": 5,
		"download_time": "5s",
		"min_speed": 1.5,
		"interval": "1h",
		"idle_timeout": "30m",
		"detour": "direct"
	}`)
	require.NoError(t, err)
	require.Len(t, options.Ranges, 2)
	assert.Equal(t, 100, options.Threads)
	assert.Equal(t, 4, options.PingTimes)
	assert.Equal(t, 200*time.Millisecond, time.Duration(options.MaxDelay))
	assert.Equal(t, 40*time.Millisecond, time.Duration(options.MinDelay))
	require.NotNil(t, options.MaxLossRate)
	assert.Zero(t, *options.MaxLossRate, "an explicit 0 decodes as 0")
	assert.False(t, options.DownloadDisabled)
	assert.Equal(t, "https://speed.cloudflare.com/__down?bytes=10485760", options.DownloadURL)
	assert.Equal(t, 5, options.DownloadCount)
	assert.Equal(t, 5*time.Second, time.Duration(options.DownloadTime))
	assert.Equal(t, 1.5, options.MinSpeed)
	assert.Equal(t, time.Hour, time.Duration(options.Interval))
	assert.Equal(t, 30*time.Minute, time.Duration(options.IdleTimeout))
	assert.Equal(t, "direct", options.Detour)
}

func TestCloudflareBestServiceOptionsUnknownField(t *testing.T) {
	var options CloudflareBestServiceOptions
	err := json.UnmarshalDisallowUnknownFields([]byte(`{"thread": 50}`), &options)
	require.ErrorContains(t, err, "unknown field")
}

func TestCloudflareBestOutboundOptionsDecode(t *testing.T) {
	var options CloudflareBestOutboundOptions
	require.NoError(t, json.Unmarshal([]byte(`{"bind_interface": "wlan0"}`), &options))
	assert.Equal(t, "wlan0", options.BindInterface)

	// The speed test is the service's now.
	for _, field := range []string{"ranges", "threads", "auto_refresh_disabled", "download_url"} {
		err := json.UnmarshalDisallowUnknownFields([]byte(`{"`+field+`": 1}`), &CloudflareBestOutboundOptions{})
		require.ErrorContains(t, err, "unknown field", field)
	}
}
