package monitor

import (
	"context"
	"syscall"
	"time"
)

func NewSystemProvider(approved ...DeviceAllowlist) *SystemProvider {
	var devices DeviceAllowlist
	if len(approved) > 0 {
		devices = approved[0]
	}
	return newProcProvider(linuxProcSource("/proc", "/sys", rootDiskUsage), time.Now, devices)
}

func rootDiskUsage(ctx context.Context) (float64, float64, error) {
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	var stats syscall.Statfs_t
	if err := syscall.Statfs("/", &stats); err != nil {
		return 0, 0, err
	}
	if stats.Bsize <= 0 || stats.Bfree > stats.Blocks || stats.Blocks == 0 {
		return 0, 0, errInvalidProbe
	}
	blockSize := float64(stats.Bsize)
	if stats.Frsize > 0 {
		blockSize = float64(stats.Frsize)
	}
	return float64(stats.Blocks-stats.Bfree) * blockSize, float64(stats.Blocks) * blockSize, ctx.Err()
}
