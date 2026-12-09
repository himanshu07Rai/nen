package metrics

import (
	"context"
	"path/filepath"
	"strconv"
	"time"
)

// Target is one container the collector should sample.
type Target struct {
	ID         string
	CgroupPath string
	PID        int
}

// CollectLoop samples every target once per interval until ctx is cancelled.
func CollectLoop(ctx context.Context, s *Sampler, interval time.Duration, targets func() []Target) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			for _, tg := range targets() {
				r := Reader{
					CgroupPath: tg.CgroupPath,
					NetDevPath: filepath.Join("/proc", strconv.Itoa(tg.PID), "net", "dev"),
				}
				snap, err := r.Read(now)
				if err != nil {
					continue // container may have just exited
				}
				s.Observe(tg.ID, snap)
			}
		}
	}
}
