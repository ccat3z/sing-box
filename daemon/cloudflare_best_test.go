package daemon

import (
	"net/netip"
	"testing"
	"time"

	"github.com/sagernet/sing-box/adapter"

	"github.com/stretchr/testify/require"
)

func TestCloudflareBestStatusToProto(t *testing.T) {
	at := time.Unix(1700000000, 0)
	status := adapter.CloudflareBestStatus{
		Tag:            "cf-best",
		Testing:        true,
		RoundStartedAt: at,
		AutoRefresh:    true,
		LastError:      "",
		Progress: &adapter.CloudflareBestProgress{
			Stage:     adapter.CloudflareBestStageDownload,
			Completed: 1,
			Total:     5,
			Attempt:   2,
		},
		Selection: &adapter.CloudflareBestSelection{
			Addr:  netip.MustParseAddr("104.16.0.7"),
			Delay: 42 * time.Millisecond,
			Speed: 8.5,
			Colo:  "SJC",
			Time:  at,
		},
	}
	require.Equal(t, &CloudflareBestStatus{
		Testing:        true,
		RoundStartedAt: at.Unix(),
		AutoRefresh:    true,
		Progress: &CloudflareBestProgress{
			Stage:     "download",
			Completed: 1,
			Total:     5,
			Attempt:   2,
		},
		Selection: &CloudflareBestSelection{
			BestIP:     "104.16.0.7",
			DelayMs:    42,
			SpeedMBps:  8.5,
			Colo:       "SJC",
			SelectedAt: at.Unix(),
		},
	}, cloudflareBestStatusToProto(status))

	require.Equal(t, &CloudflareBestStatus{AutoRefresh: true, Error: "no reachable ip"},
		cloudflareBestStatusToProto(adapter.CloudflareBestStatus{AutoRefresh: true, LastError: "no reachable ip"}))
}
