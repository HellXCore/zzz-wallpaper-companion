//go:build linux

package systemstats

import (
	"encoding/binary"
	"log"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

type linuxStatsCollector struct {
	prevIdle, prevTotal  uint64
	prevNet              map[string][2]uint64
	prevAt               time.Time
	smoothDown, smoothUp *float64
	gpuBusyPath          string // amdgpu sysfs
	gpuFD                int    // i915 perf counter
	gpuPrev              uint64
	gpuPrevAt            time.Time
	gpuHas               bool
}

func newSystemStatsCollector() systemStatsCollector {
	c := &linuxStatsCollector{prevNet: readNetCounters(), prevAt: time.Now(), gpuFD: -1}
	c.prevIdle, c.prevTotal = readCPUCounters()
	if paths, _ := filepath.Glob("/sys/class/drm/card*/device/gpu_busy_percent"); len(paths) > 0 {
		c.gpuBusyPath = paths[0]
	} else if fd, ok := openIntelGPUPerf(); ok {
		c.gpuFD = fd
	}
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

	if c.gpuBusyPath != "" {
		if data, err := os.ReadFile(c.gpuBusyPath); err == nil {
			if v, err := strconv.ParseFloat(strings.TrimSpace(string(data)), 64); err == nil {
				v = math.Round(math.Max(0, math.Min(100, v))*10) / 10
				s.GPU = &v
			}
		}
	} else if c.gpuFD >= 0 {
		if cur, ok := readPerfCounter(c.gpuFD); ok {
			dt := now.Sub(c.gpuPrevAt).Seconds()
			if c.gpuHas && dt > 0 && cur >= c.gpuPrev {
				pct := float64(cur-c.gpuPrev) / (dt * 1e9) * 100
				pct = math.Round(math.Max(0, math.Min(100, pct))*10) / 10
				s.GPU = &pct
			}
			c.gpuPrev, c.gpuPrevAt, c.gpuHas = cur, now, true
		}
	}
	return s
}

func (c *linuxStatsCollector) Close() {
	if c.gpuFD >= 0 {
		_ = syscall.Close(c.gpuFD)
	}
}

// openIntelGPUPerf opens the i915 "actual-busy-all" (or "busy-all") PMU counter,
// the same source intel_gpu_top reads. The counter accumulates GPU-busy nanoseconds.
func openIntelGPUPerf() (int, bool) {
	typeBody, err := os.ReadFile("/sys/bus/event_source/devices/i915/type")
	if err != nil {
		return -1, false
	}
	pmuType, err := strconv.ParseUint(strings.TrimSpace(string(typeBody)), 10, 32)
	if err != nil {
		return -1, false
	}
	var config uint64
	var found bool
	for _, ev := range []string{"actual-busy-all", "busy-all"} {
		body, err := os.ReadFile("/sys/bus/event_source/devices/i915/events/" + ev)
		if err != nil {
			continue
		}
		s := strings.TrimPrefix(strings.TrimSpace(string(body)), "config=")
		c, err := strconv.ParseUint(s, 0, 64)
		if err != nil {
			continue
		}
		config, found = c, true
		break
	}
	if !found {
		return -1, false
	}
	var attr [128]byte
	binary.LittleEndian.PutUint32(attr[0:4], uint32(pmuType))
	binary.LittleEndian.PutUint32(attr[4:8], 64) // PERF_ATTR_SIZE_VER0
	binary.LittleEndian.PutUint64(attr[8:16], config)
	attr[40] = 1<<5 | 1<<6 // exclude_kernel | exclude_hv
	fd, _, errno := syscall.Syscall6(syscall.SYS_PERF_EVENT_OPEN,
		uintptr(unsafe.Pointer(&attr[0])), ^uintptr(0), 0, ^uintptr(0), 0, 0) // pid=-1, cpu=0, group=-1
	if errno != 0 {
		log.Printf("i915 GPU perf counter unavailable: %v (try: sudo setcap cap_perfmon+ep <binary>)", errno)
		return -1, false
	}
	return int(fd), true
}

func readPerfCounter(fd int) (uint64, bool) {
	var b [8]byte
	n, err := syscall.Read(fd, b[:])
	if err != nil || n != 8 {
		return 0, false
	}
	return binary.LittleEndian.Uint64(b[:]), true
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
		if name == "lo" || strings.HasPrefix(name, "veth") || strings.HasPrefix(name, "docker") ||
			strings.HasPrefix(name, "br-") || strings.HasPrefix(name, "virbr") ||
			strings.HasPrefix(name, "tun") || strings.HasPrefix(name, "tap") || strings.HasPrefix(name, "wg") {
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
