package monitor

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func linuxProcSource(procRoot, sysRoot string, disk func(context.Context) (float64, float64, error)) procSource {
	return procSource{
		read: func(ctx context.Context, name string) (string, error) {
			return readProbe(ctx, filepath.Join(procRoot, name), maxProcRead)
		},
		disk: disk,
		deviceID: func(ctx context.Context, kind, name string) (string, error) {
			if kind == "network" {
				return readDeviceNumber(ctx, filepath.Join(sysRoot, "class", "net", name, "ifindex"))
			}
			// /sys/block contains whole devices. A partition in diskstats has no entry here.
			base := filepath.Join(sysRoot, "block", name)
			if _, err := readProbe(ctx, filepath.Join(base, "dev"), 64); err != nil {
				return "", err
			}
			seq, err := readDeviceNumber(ctx, filepath.Join(base, "diskseq"))
			if errors.Is(err, fs.ErrNotExist) {
				// Kernels without diskseq still provide the major/minor identity in diskstats.
				return "", nil
			}
			return seq, err
		},
		process: func(ctx context.Context, pid int) (procProcess, error) {
			if err := ctx.Err(); err != nil {
				return procProcess{}, err
			}
			// Hold the authorized proc directory open across both stat reads and the FD count.
			root, err := os.OpenRoot(filepath.Join(procRoot, strconv.Itoa(pid)))
			if err != nil {
				return procProcess{}, err
			}
			return procProcess{
				stat: func(ctx context.Context) (string, error) {
					return readProbeOpen(ctx, 4096, func() (*os.File, error) { return root.Open("stat") })
				},
				fdCount: func(ctx context.Context) (int, error) {
					return countFDNames(ctx, root)
				},
				close: func() { _ = root.Close() },
			}, nil
		},
	}
}

const maxProcRead = 1 << 20

func readProbe(ctx context.Context, name string, limit int64) (string, error) {
	return readProbeOpen(ctx, limit, func() (*os.File, error) { return os.Open(name) })
}

func readProbeOpen(ctx context.Context, limit int64, open func() (*os.File, error)) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	f, err := open()
	if err != nil {
		return "", err
	}
	defer f.Close()
	content, err := io.ReadAll(io.LimitReader(probeReader{ctx, f}, limit+1))
	if err != nil {
		return "", err
	}
	if int64(len(content)) > limit {
		return "", errInvalidProbe
	}
	return string(content), ctx.Err()
}

type probeReader struct {
	context.Context
	io.Reader
}

func (r probeReader) Read(buf []byte) (int, error) {
	if err := r.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(buf)
}

func readDeviceNumber(ctx context.Context, path string) (string, error) {
	content, err := readProbe(ctx, path, 64)
	if err != nil {
		return "", err
	}
	number := strings.TrimSpace(content)
	if _, err := strconv.ParseUint(number, 10, 64); err != nil {
		return "", errInvalidProbe
	}
	return number, nil
}

func countFDNames(ctx context.Context, root *os.Root) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	dir, err := root.Open("fd")
	if err != nil {
		return 0, err
	}
	defer dir.Close()
	var count int
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		// Count directory names only. Never inspect or open an FD target.
		names, err := dir.Readdirnames(128)
		count += len(names)
		if count > 1<<20 {
			return 0, errInvalidProbe
		}
		if err == io.EOF {
			return count, ctx.Err()
		}
		if err != nil {
			return 0, err
		}
	}
}
