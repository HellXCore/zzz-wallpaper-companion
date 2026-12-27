//go:build linux

package systemstats

import (
	"math"
	"os"
	"strconv"
	"strings"
	"time"
)

type linuxStatsCollector struct {
	prevIdle, prevTotal  uint64
	prevNet              map[string][2]uint64
	prevAt               time.Time
	smoothDown, smoothUp *float64
	gpuClients           map[string]map[string]uint64
	gpuAt                time.Time
	gpuReady             bool
	gpuPaths             []string
	gpuScanAt            time.Time
}

func newSystemStatsCollector() systemStatsCollector {
	c := &linuxStatsCollector{
		prevNet:    readNetCounters(),
		prevAt:     time.Now(),
		gpuClients: map[string]map[string]uint64{},
		gpuAt:      time.Now(),
	}
	c.prevIdle, c.prevTotal = readCPUCounters()
	return c
}

func (c *linuxStatsCollector) Sample() SystemStatsSnapshot {
	now := time.Now()
	s := SystemStatsSnapshot{SampledAt: now.UnixMilli()}

	idle, total := readCPUCounters()
	if total > c.prevTotal && idle >= c.prevIdle {
		busy := 100 * float64((total-c.prevTotal)-(idle-c.prevIdle)) / float64(total-c.prevTotal)
		s.CPU = math.Round(math.Max(0, math.Min(100, busy))*10) / 10
	}
	c.prevIdle, c.prevTotal = idle, total

	if memTotal, memAvail, ok := readMeminfo(); ok && memTotal > 0 {
		s.MemoryTotal, s.MemoryUsed = memTotal, memTotal-memAvail
		s.Memory = math.Round(float64(memTotal-memAvail)/float64(memTotal)*1000) / 10
	}
	if up, ok := readUptime(); ok {
		s.Uptime = up
	}

	elapsed := now.Sub(c.prevAt).Seconds()
	netNow := readNetCounters()
	if elapsed >= 0.2 && len(c.prevNet) > 0 {
		var down, up float64
		for name, cur := range netNow {
			prev, ok := c.prevNet[name]
			if !ok || cur[0] < prev[0] || cur[1] < prev[1] {
				continue
			}
			down += float64(cur[0]-prev[0]) / elapsed
			up += float64(cur[1]-prev[1]) / elapsed
		}
		d, u := smoothRate(c.smoothDown, down), smoothRate(c.smoothUp, up)
		c.smoothDown, c.smoothUp = &d, &u
		dr, ur := uint64(d), uint64(u)
		s.NetDown, s.NetUp = &dr, &ur
	}
	c.prevNet, c.prevAt = netNow, now

	s.GPU = c.sampleGPU(now)
	return s
}

func (*linuxStatsCollector) Close() {}

func (c *linuxStatsCollector) sampleGPU(now time.Time) *float64 {
	if len(c.gpuPaths) == 0 || now.Sub(c.gpuScanAt) >= 5*time.Second {
		c.gpuPaths = discoverDRMPaths()
		c.gpuScanAt = now
	}
	cur := readDRMCounters(c.gpuPaths)
	dt := now.Sub(c.gpuAt).Seconds()
	prev := c.gpuClients
	c.gpuClients, c.gpuAt = cur, now
	if !c.gpuReady || dt <= 0 {
		c.gpuReady = true
		return nil
	}
	delta := map[string]uint64{}
	for key, engines := range cur {
		p := prev[key]
		for e, v := range engines {
			if pv, ok := p[e]; ok && v >= pv {
				delta[e] += v - pv
			}
		}
	}
	var best float64
	for _, d := range delta {
		if pct := float64(d) / (dt * 1e9) * 100; pct > best {
			best = pct
		}
	}
	best = math.Round(math.Min(100, best)*10) / 10
	return &best
}

func discoverDRMPaths() []string {
	var out []string
	procs, err := os.ReadDir("/proc")
	if err != nil {
		return out
	}
	for _, p := range procs {
		pid := p.Name()
		if !isAllDigits(pid) {
			continue
		}
		fdDir := "/proc/" + pid + "/fd"
		fds, err := os.ReadDir(fdDir)
		if err != nil {
			continue
		}
		for _, f := range fds {
			if link, err := os.Readlink(fdDir + "/" + f.Name()); err == nil && strings.HasPrefix(link, "/dev/dri/") {
				out = append(out, "/proc/"+pid+"/fdinfo/"+f.Name())
			}
		}
	}
	return out
}

func readDRMCounters(paths []string) map[string]map[string]uint64 {
	out := map[string]map[string]uint64{}
	for _, path := range paths {
		body, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		key, engines := parseDRMFdinfo(string(body))
		if key == "" || len(engines) == 0 {
			continue
		}
		dst := out[key]
		if dst == nil {
			dst = map[string]uint64{}
			out[key] = dst
		}
		for e, v := range engines {
			if v > dst[e] {
				dst[e] = v
			}
		}
	}
	return out
}

func parseDRMFdinfo(text string) (string, map[string]uint64) {
	var client, pdev string
	engines := map[string]uint64{}
	for _, line := range strings.Split(text, "\n") {
		colon := strings.Index(line, ":")
		if colon < 0 {
			continue
		}
		key := strings.TrimSpace(line[:colon])
		val := strings.TrimSpace(line[colon+1:])
		switch {
		case key == "drm-client-id":
			client = val
		case key == "drm-pdev":
			pdev = val
		case strings.HasPrefix(key, "drm-engine-"):
			if fields := strings.Fields(val); len(fields) > 0 {
				if v, err := strconv.ParseUint(fields[0], 10, 64); err == nil {
					engines[strings.TrimPrefix(key, "drm-engine-")] = v
				}
			}
		}
	}
	if client == "" {
		return "", nil
	}
	return pdev + "/" + client, engines
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func defaultRouteIface() string {
	data, err := os.ReadFile("/proc/net/route")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n")[1:] {
		f := strings.Fields(line)
		if len(f) >= 2 && f[1] == "00000000" {
			return f[0]
		}
	}
	return ""
}

func readCPUCounters() (idle, total uint64) {
	data, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, 0
	}
	line, _, _ := strings.Cut(string(data), "\n")
	fields := strings.Fields(line)
	if len(fields) < 5 || fields[0] != "cpu" {
		return 0, 0
	}
	for i, f := range fields[1:] {
		if i >= 8 {
			break
		}
		v, err := strconv.ParseUint(f, 10, 64)
		if err != nil {
			continue
		}
		total += v
		if i == 3 || i == 4 {
			idle += v
		}
	}
	return idle, total
}

func readMeminfo() (total, available uint64, ok bool) {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, 0, false
	}
	var ht, ha bool
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		v, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			total, ht = v*1024, true
		case "MemAvailable:":
			available, ha = v*1024, true
		}
	}
	return total, available, ht && ha
}

func readUptime() (uint64, bool) {
	data, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0, false
	}
	fields := strings.Fields(string(data))
	if len(fields) == 0 {
		return 0, false
	}
	v, err := strconv.ParseFloat(fields[0], 64)
	return uint64(v), err == nil
}

func readNetCounters() map[string][2]uint64 {
	out := map[string][2]uint64{}
	def := defaultRouteIface()
	data, err := os.ReadFile("/proc/net/dev")
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(data), "\n") {
		colon := strings.Index(line, ":")
		if colon < 0 {
			continue
		}
		name := strings.TrimSpace(line[:colon])
		virtual := name == "lo" || strings.HasPrefix(name, "veth") || strings.HasPrefix(name, "docker") ||
			strings.HasPrefix(name, "br-") || strings.HasPrefix(name, "virbr") ||
			strings.HasPrefix(name, "tun") || strings.HasPrefix(name, "tap") || strings.HasPrefix(name, "wg")
		if virtual && name != def {
			continue
		}
		fields := strings.Fields(line[colon+1:])
		if len(fields) < 16 {
			continue
		}
		rx, e1 := strconv.ParseUint(fields[0], 10, 64)
		tx, e2 := strconv.ParseUint(fields[8], 10, 64)
		if e1 == nil && e2 == nil {
			out[name] = [2]uint64{rx, tx}
		}
	}
	return out
}
