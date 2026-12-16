package daemon

import (
	"math"

	"github.com/sagernet/sing-box/adapter"
)

func cloudflareBestStatusToProto(status adapter.CloudflareBestStatus) *CloudflareBestStatus {
	message := &CloudflareBestStatus{
		Testing:     status.Testing,
		AutoRefresh: status.AutoRefresh,
		Error:       status.LastError,
	}
	if !status.RoundStartedAt.IsZero() {
		message.RoundStartedAt = status.RoundStartedAt.Unix()
	}
	if progress := status.Progress; progress != nil {
		message.Progress = &CloudflareBestProgress{
			Stage:     progress.Stage,
			Completed: int32(progress.Completed),
			Total:     int32(progress.Total),
			Attempt:   int32(progress.Attempt),
		}
	}
	if status.Selection != nil {
		selection := &CloudflareBestSelection{
			BestIP:    status.Selection.Addr.String(),
			DelayMs:   int32(min(status.Selection.Delay.Milliseconds(), math.MaxInt32)),
			SpeedMBps: status.Selection.Speed,
			Colo:      status.Selection.Colo,
		}
		if !status.Selection.Time.IsZero() {
			selection.SelectedAt = status.Selection.Time.Unix()
		}
		message.Selection = selection
	}
	return message
}
