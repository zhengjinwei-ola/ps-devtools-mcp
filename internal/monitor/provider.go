package monitor

import (
	"context"
	"errors"
	"io/fs"
	"math"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

type HostReading struct {
	Values     map[string]float64
	Quality    string
	Error      string
	Scope      string
	TotalTicks uint64
	HasTotal   bool
	Cores      int
	BootID     int64
	Devices    []DeviceReading
}

type ProcessReading struct {
	Values     map[string]float64
	Quality    string
	Error      string
	StartTicks uint64
	CPUTicks   uint64
	StartedAt  *time.Time
	Valid      bool
}

// DeviceAllowlist is server-side configuration. An empty list disables the corresponding rate probe.
type DeviceAllowlist struct {
	Interfaces   []string
	BlockDevices []string
}

type DeviceReading struct {
	Name   string             `json:"name"`
	Kind   string             `json:"kind"`
	Values map[string]float64 `json:"metrics"`
}

type procSource struct {
	read     func(context.Context, string) (string, error)
	disk     func(context.Context) (used, total float64, err error)
	deviceID func(context.Context, string, string) (string, error)
	process  func(context.Context, int) (procProcess, error)
}

type procProcess struct {
	stat    func(context.Context) (string, error)
	fdCount func(context.Context) (int, error)
	close   func()
}

// SystemProvider samples the local procfs view. Host calls have a single scheduling owner.
// Process calls may run concurrently, using the latest valid boot timestamp.
type SystemProvider struct {
	source      procSource
	devices     DeviceAllowlist
	now         func() time.Time
	bootSeconds atomic.Int64
	previous    hostCounters
}

func newProcProvider(source procSource, now func() time.Time, devices DeviceAllowlist) *SystemProvider {
	return &SystemProvider{
		source: source,
		now:    now,
		devices: DeviceAllowlist{
			Interfaces:   deviceNames(devices.Interfaces),
			BlockDevices: deviceNames(devices.BlockDevices),
		},
	}
}

const maxApprovedDevices = 32

func deviceNames(names []string) []string {
	result := make([]string, 0, min(len(names), maxApprovedDevices))
	seen := make(map[string]bool)
	for _, name := range names {
		if name == "" || name == "." || name == ".." || len(name) > 64 || seen[name] {
			continue
		}
		if strings.ContainsFunc(name, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_.", r))
		}) {
			continue
		}
		seen[name] = true
		result = append(result, name)
		if len(result) == maxApprovedDevices {
			break
		}
	}
	return result
}

type hostCounters struct {
	at      time.Time
	boot    int64
	valid   bool
	cores   int
	cpu     [8]uint64
	network map[string]deviceCounter
	block   map[string]deviceCounter
}

type deviceCounter struct {
	id            string
	first, second uint64
}

func (p *SystemProvider) Host(ctx context.Context) HostReading {
	if p.source.read == nil {
		return HostReading{Quality: "unsupported", Error: "platform_unsupported"}
	}
	current := hostCounters{at: p.now()}
	reading := HostReading{Values: make(map[string]float64), Quality: "ok", Scope: "namespace"}
	values := reading.Values
	problem := func(code string) {
		if reading.Error == "" {
			reading.Error = code
		}
	}
	read := func(name string) string {
		text, err := p.source.read(ctx, name)
		if err != nil {
			problem(probeError(err))
		}
		return text
	}
	stat := read("stat")
	current.cpu, current.cores, current.boot, current.valid = parseHostStat(stat)
	if current.cores > 0 {
		reading.Cores = current.cores
		values["cores"] = float64(current.cores)
	}
	if current.boot > 0 {
		reading.BootID = current.boot
	}
	if current.valid {
		reading.TotalTicks, reading.HasTotal = sumTicks(current.cpu[:])
	}
	if reading.HasTotal && p.previous.valid && p.previous.boot == current.boot && p.previous.cores == current.cores {
		if cpu, ok := cpuPercentage(p.previous.cpu, current.cpu); ok {
			values["cpu_pct"] = cpu
		}
	}
	if !reading.HasTotal || current.cores == 0 || current.boot == 0 {
		current.valid = false
		problem("incomplete_data")
	}
	if total, available, ok := parseMemory(read("meminfo")); ok {
		values["memory_total_bytes"] = total
		values["memory_used_bytes"] = total - available
	} else {
		problem("incomplete_data")
	}
	load := strings.Fields(read("loadavg"))
	for i, key := range []string{"load1", "load5", "load15"} {
		if v, ok := nonnegativeFloat(load, i); ok {
			values[key] = v
		} else {
			problem("incomplete_data")
		}
	}
	if v, ok := nonnegativeFloat(strings.Fields(read("uptime")), 0); ok {
		values["uptime_sec"] = v
	} else {
		problem("incomplete_data")
	}
	used, total, err := p.source.disk(ctx)
	if err != nil {
		problem(probeError(err))
	} else {
		values["disk_used_bytes"], values["disk_total_bytes"] = used, total
	}
	v4, ok4 := countEstablished(read("net/tcp"))
	v6, ok6 := countEstablished(read("net/tcp6"))
	if ok4 && ok6 {
		values["tcp_established"] = float64(v4 + v6)
	} else {
		problem("incomplete_data")
	}
	seconds := current.at.Sub(p.previous.at).Seconds()
	if current.boot == 0 || current.boot != p.previous.boot {
		seconds = 0
	}
	if len(p.devices.Interfaces) > 0 {
		var complete bool
		current.network, complete = p.collectDevices(ctx, &reading, "network", read("net/dev"), p.devices.Interfaces, p.previous.network, seconds)
		if !complete {
			problem("incomplete_data")
		}
	}
	if len(p.devices.BlockDevices) > 0 {
		var complete bool
		current.block, complete = p.collectDevices(ctx, &reading, "block", read("diskstats"), p.devices.BlockDevices, p.previous.block, seconds)
		if !complete {
			problem("incomplete_data")
		}
	}
	if len(p.devices.Interfaces) == 0 || len(p.devices.BlockDevices) == 0 {
		problem("devices_unconfigured")
	}
	if ctx.Err() != nil {
		p.previous = hostCounters{}
		return HostReading{Quality: "unavailable", Error: probeError(ctx.Err()), Scope: reading.Scope}
	}
	p.bootSeconds.Store(current.boot)
	p.previous = current
	if len(values) == 0 {
		reading.Quality = "unavailable"
	} else if reading.Error != "" {
		reading.Quality = "partial"
	}
	return reading
}

// processCPU reads only the aggregate denominator at the process sampling boundary.
func (p *SystemProvider) processCPU(ctx context.Context) (total uint64, cores int, boot int64, valid bool) {
	if p.source.read == nil {
		return 0, 0, 0, false
	}
	text, err := p.source.read(ctx, "stat")
	if err != nil || ctx.Err() != nil {
		return 0, 0, 0, false
	}
	ticks, cores, boot, ok := parseHostStat(text)
	total, valid = sumTicks(ticks[:])
	if boot > 0 {
		p.bootSeconds.Store(boot)
	}
	return total, cores, boot, valid && ok && cores > 0 && boot > 0
}

func parseHostStat(text string) (ticks [8]uint64, cores int, boot int64, valid bool) {
	for line := range strings.SplitSeq(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "cpu":
			valid = len(fields) >= len(ticks)+1
			if valid {
				for i := range ticks {
					value, err := strconv.ParseUint(fields[i+1], 10, 64)
					ticks[i] = value
					valid = valid && err == nil
				}
			}
		case "btime":
			if v, err := strconv.ParseInt(fields[1], 10, 64); err == nil && v > 0 {
				boot = v
			}
		default:
			if suffix, ok := strings.CutPrefix(fields[0], "cpu"); ok {
				if _, err := strconv.ParseUint(suffix, 10, 32); err == nil {
					cores++
				}
			}
		}
	}
	return ticks, cores, boot, valid
}

func sumTicks(ticks []uint64) (uint64, bool) {
	var total uint64
	for _, tick := range ticks {
		if math.MaxUint64-total < tick {
			return 0, false
		}
		total += tick
	}
	return total, true
}

func cpuPercentage(previous, current [8]uint64) (float64, bool) {
	var delta [8]uint64
	for i := range delta {
		if current[i] < previous[i] {
			return 0, false
		}
		delta[i] = current[i] - previous[i]
	}
	total, ok := sumTicks(delta[:])
	if !ok || total == 0 {
		return 0, false
	}
	return 100 * float64(total-delta[3]-delta[4]) / float64(total), true
}

func parseMemory(text string) (total, available float64, valid bool) {
	var gotTotal, gotAvailable bool
	for line := range strings.SplitSeq(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[2] != "kB" {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			total, gotTotal = nonnegativeFloat(fields, 1)
		case "MemAvailable:":
			available, gotAvailable = nonnegativeFloat(fields, 1)
		}
	}
	return total * 1024, available * 1024, gotTotal && gotAvailable && total > 0 && available <= total && total <= math.MaxUint64
}

func nonnegativeFloat(fields []string, index int) (float64, bool) {
	if index >= len(fields) {
		return 0, false
	}
	v, err := strconv.ParseFloat(fields[index], 64)
	return v, err == nil && v >= 0 && !math.IsInf(v, 0)
}

func countEstablished(text string) (int, bool) {
	lines := strings.SplitSeq(strings.TrimSpace(text), "\n")
	var count int
	header := true
	for line := range lines {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			return 0, false
		}
		if header {
			if fields[3] != "st" {
				return 0, false
			}
			header = false
			continue
		}
		if _, err := strconv.ParseUint(fields[3], 16, 8); err != nil {
			return 0, false
		}
		if fields[3] == "01" {
			count++
		}
	}
	return count, !header
}

func (p *SystemProvider) collectDevices(ctx context.Context, reading *HostReading, kind, content string, names []string, previous map[string]deviceCounter, seconds float64) (map[string]deviceCounter, bool) {
	current := make(map[string]deviceCounter, len(names))
	for line := range strings.SplitSeq(content, "\n") {
		name, counters, ok := parseDevice(kind, line)
		if ok {
			for _, approved := range names {
				if name != approved {
					continue
				}
				id, err := p.source.deviceID(ctx, kind, name)
				if err == nil {
					counters.id += "/" + id
					current[name] = counters
				}
				break
			}
		}
	}
	complete := len(current) == len(names)
	coherent := complete && seconds > 0
	scale := 1.0
	keys := [2]string{"rx_bps", "tx_bps"}
	if kind == "block" {
		scale = 512
		keys = [2]string{"read_bps", "write_bps"}
	}
	var first, second float64
	for _, name := range names {
		c, exists := current[name]
		if !exists {
			continue
		}
		d := DeviceReading{Name: name, Kind: kind, Values: make(map[string]float64, 2)}
		if old, ok := previous[name]; ok && old.id == c.id && c.first >= old.first && c.second >= old.second && seconds > 0 {
			a, b := float64(c.first-old.first)*scale/seconds, float64(c.second-old.second)*scale/seconds
			d.Values[keys[0]], d.Values[keys[1]] = a, b
			first += a
			second += b
		} else {
			coherent = false
		}
		reading.Devices = append(reading.Devices, d)
	}
	if coherent {
		reading.Values[keys[0]], reading.Values[keys[1]] = first, second
	}
	return current, complete
}

func parseDevice(kind, line string) (string, deviceCounter, bool) {
	var name, id string
	var counters []string
	var first, second int
	if kind == "network" {
		var rest string
		var ok bool
		name, rest, ok = strings.Cut(line, ":")
		if !ok {
			return "", deviceCounter{}, false
		}
		name, counters, first, second = strings.TrimSpace(name), strings.Fields(rest), 0, 8
	} else {
		fields := strings.Fields(line)
		if len(fields) < 10 {
			return "", deviceCounter{}, false
		}
		name, id, counters, first, second = fields[2], fields[0]+":"+fields[1], fields, 5, 9
	}
	if len(counters) <= second {
		return "", deviceCounter{}, false
	}
	a, errA := strconv.ParseUint(counters[first], 10, 64)
	b, errB := strconv.ParseUint(counters[second], 10, 64)
	return name, deviceCounter{id: id, first: a, second: b}, errA == nil && errB == nil
}

func (p *SystemProvider) Process(ctx context.Context, pid int) ProcessReading {
	return p.readProcess(ctx, pid, nil, false)
}

func (p *SystemProvider) processAuthorized(ctx context.Context, pid int, expected *time.Time) ProcessReading {
	return p.readProcess(ctx, pid, expected, true)
}

func (p *SystemProvider) readProcess(ctx context.Context, pid int, expected *time.Time, verify bool) ProcessReading {
	if p.source.process == nil {
		return ProcessReading{Quality: "unsupported", Error: "platform_unsupported"}
	}
	boot := p.bootSeconds.Load()
	if verify && (expected == nil || boot <= 0) {
		return ProcessReading{Quality: "unavailable", Error: "identity_unverified"}
	}
	if pid <= 0 {
		return ProcessReading{Quality: "unavailable", Error: "process_unknown"}
	}
	proc, err := p.source.process(ctx, pid)
	if err != nil {
		return ProcessReading{Quality: "unavailable", Error: processProbeError(err)}
	}
	defer proc.close()
	first, err := readProcessStat(ctx, proc, pid)
	if err != nil {
		return ProcessReading{Quality: "unavailable", Error: processProbeError(err)}
	}
	started := processStart(boot, first.StartTicks)
	if verify && !sameProcessStart(started, expected) {
		return ProcessReading{Quality: "unavailable", Error: "identity_changed"}
	}
	fds, fdErr := proc.fdCount(ctx)
	last, err := readProcessStat(ctx, proc, pid)
	if err != nil {
		return ProcessReading{Quality: "unavailable", Error: processProbeError(err)}
	}
	if last.StartTicks != first.StartTicks {
		return ProcessReading{Quality: "unavailable", Error: "process_changed"}
	}
	if fdErr != nil {
		last.Quality, last.Error = "partial", processProbeError(fdErr)
	} else {
		last.Values["fd_count"] = float64(fds)
	}
	last.StartedAt = started
	return last
}

func processStart(boot int64, ticks uint64) *time.Time {
	if boot > 0 {
		// Linux procfs exposes USER_HZ (100 ticks/second on Go's Linux architectures).
		const userHZ = 100
		if seconds := ticks / userHZ; seconds <= uint64(math.MaxInt64-boot) {
			at := time.Unix(boot+int64(seconds), int64(ticks%userHZ)*int64(time.Second/userHZ)).UTC()
			return &at
		}
	}
	return nil
}

var errInvalidProbe = errors.New("invalid probe data")

func readProcessStat(ctx context.Context, proc procProcess, pid int) (ProcessReading, error) {
	if err := ctx.Err(); err != nil {
		return ProcessReading{}, err
	}
	text, err := proc.stat(ctx)
	if err != nil {
		return ProcessReading{}, err
	}
	start, end := strings.IndexByte(text, '('), strings.LastIndexByte(text, ')')
	if start < 1 || end <= start || strings.TrimSpace(text[:start]) != strconv.Itoa(pid) {
		return ProcessReading{}, errInvalidProbe
	}
	// comm may contain whitespace and right parentheses. The final ')' ends it.
	fields := strings.Fields(text[end+1:])
	if len(fields) < 22 || len(fields[0]) != 1 {
		return ProcessReading{}, errInvalidProbe
	}
	if fields[0] == "Z" || fields[0] == "X" || fields[0] == "x" {
		return ProcessReading{}, fs.ErrNotExist
	}
	user, e1 := strconv.ParseUint(fields[11], 10, 64)
	system, e2 := strconv.ParseUint(fields[12], 10, 64)
	threads, e3 := strconv.ParseUint(fields[17], 10, 64)
	started, e4 := strconv.ParseUint(fields[19], 10, 64)
	rss, e5 := strconv.ParseUint(fields[21], 10, 64)
	if e1 != nil || e2 != nil || e3 != nil || e4 != nil || e5 != nil || math.MaxUint64-user < system {
		return ProcessReading{}, errInvalidProbe
	}
	return ProcessReading{
		Quality: "ok", Valid: true, StartTicks: started, CPUTicks: user + system,
		Values: map[string]float64{"rss_bytes": float64(rss) * float64(os.Getpagesize()), "threads": float64(threads)},
	}, nil
}

func probeError(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, fs.ErrPermission):
		return "permission_denied"
	case errors.Is(err, errInvalidProbe):
		return "invalid_data"
	default:
		return "probe_unavailable"
	}
}

func processProbeError(err error) string {
	if errors.Is(err, fs.ErrNotExist) {
		return "process_exited"
	}
	return probeError(err)
}
