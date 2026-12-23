package sysmon

import (
	"errors"
	"math"
	"sort"
	"strconv"
	"strings"
)

// cpuTimes is the aggregate or per-core counter pair used for a CPU
// usage delta. Keep guest/guest_nice out of total because Linux already
// accounts them in user/nice.
type cpuTimes struct {
	total uint64
	idle  uint64
}

func parseCPUTimes(data string) (all cpuTimes, cores []cpuTimes, err error) {
	type coreEntry struct {
		index int
		times cpuTimes
	}
	var entries []coreEntry
	for _, line := range strings.Split(data, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || !strings.HasPrefix(fields[0], "cpu") {
			continue
		}
		if len(fields) < 9 {
			continue
		}
		var vals [8]uint64
		bad := false
		for i := 0; i < 8; i++ {
			v, e := strconv.ParseUint(fields[i+1], 10, 64)
			if e != nil {
				bad = true
				break
			}
			vals[i] = v
		}
		if bad {
			continue
		}
		t := cpuTimes{total: 0, idle: vals[3] + vals[4]}
		for _, v := range vals {
			t.total += v
		}
		if fields[0] == "cpu" {
			all = t
			continue
		}
		idx, e := strconv.Atoi(strings.TrimPrefix(fields[0], "cpu"))
		if e != nil || idx < 0 {
			continue
		}
		entries = append(entries, coreEntry{index: idx, times: t})
	}
	if all.total == 0 {
		return cpuTimes{}, nil, errors.New("no aggregate cpu line")
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].index < entries[j].index })
	cores = make([]cpuTimes, len(entries))
	for i, e := range entries {
		cores[i] = e.times
	}
	return all, cores, nil
}

func cpuUsagePercent(prev, cur cpuTimes) float64 {
	if cur.total <= prev.total {
		return 0
	}
	total := cur.total - prev.total
	idle := uint64(0)
	if cur.idle > prev.idle {
		idle = cur.idle - prev.idle
	}
	if idle > total {
		return 0
	}
	pct := float64(total-idle) * 100 / float64(total)
	return clampPercent(pct)
}

func clampPercent(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

type memInfo struct {
	total, free, available, buffers, cached, swapTotal, swapFree uint64
	hasAvailable                                                 bool
}

func parseMeminfo(data string) memInfo {
	var m memInfo
	for _, line := range strings.Split(data, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		key := strings.TrimSuffix(fields[0], ":")
		v, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		const kib = 1024
		switch key {
		case "MemTotal":
			m.total = v * kib
		case "MemFree":
			m.free = v * kib
		case "MemAvailable":
			m.available = v * kib
			m.hasAvailable = true
		case "Buffers":
			m.buffers = v * kib
		case "Cached":
			m.cached = v * kib
		case "SwapTotal":
			m.swapTotal = v * kib
		case "SwapFree":
			m.swapFree = v * kib
		}
	}
	if !m.hasAvailable {
		m.available = m.free + m.buffers + m.cached
	}
	if m.available > m.total {
		m.available = m.total
	}
	return m
}

func parseLoadavg(data string) (l1, l5, l15 float64) {
	f := strings.Fields(data)
	if len(f) > 0 {
		l1, _ = strconv.ParseFloat(f[0], 64)
	}
	if len(f) > 1 {
		l5, _ = strconv.ParseFloat(f[1], 64)
	}
	if len(f) > 2 {
		l15, _ = strconv.ParseFloat(f[2], 64)
	}
	return
}

func parseFirstFloat(data string) float64 {
	f := strings.Fields(data)
	if len(f) == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(f[0], 64)
	return v
}

func parseBootTime(data string) int64 {
	for _, line := range strings.Split(data, "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && f[0] == "btime" {
			v, _ := strconv.ParseInt(f[1], 10, 64)
			return v
		}
	}
	return 0
}

func parseTemp(raw string) (float64, bool) {
	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil {
		return 0, false
	}
	if v > 1000 {
		v /= 1000
	}
	if v < -50 || v > 150 {
		return 0, false
	}
	return v, true
}

type diskIO struct {
	readBytes  uint64
	writeBytes uint64
}

// parseDiskstats parses /proc/diskstats and keeps only names present in
// include (normally the whole-device names from /sys/block). Sectors in
// this kernel interface are always 512 bytes.
func parseDiskstats(data string, include map[string]bool) map[string]diskIO {
	out := map[string]diskIO{}
	for _, line := range strings.Split(data, "\n") {
		f := strings.Fields(line)
		if len(f) < 10 {
			continue
		}
		name := f[2]
		if include != nil && !include[name] {
			continue
		}
		rd, err1 := strconv.ParseUint(f[5], 10, 64)
		wr, err2 := strconv.ParseUint(f[9], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		out[name] = diskIO{readBytes: rd * 512, writeBytes: wr * 512}
	}
	return out
}

func parseCPUFrequencyMHz(data string) float64 {
	var sum float64
	n := 0
	for _, line := range strings.Split(data, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok || !strings.HasPrefix(strings.TrimSpace(k), "cpu MHz") {
			continue
		}
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err == nil && f > 0 && f < 10000 {
			sum += f
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return sum / float64(n)
}

type procStat struct {
	name       string
	state      string
	utime      uint64
	stime      uint64
	threads    int
	startTicks uint64
	rssPages   uint64
}

// parseProcPidStat parses /proc/<pid>/stat. comm can contain spaces and
// parentheses, so use the LAST ')' as the delimiter.
func parseProcPidStat(data string) (procStat, error) {
	left := strings.IndexByte(data, '(')
	right := strings.LastIndexByte(data, ')')
	if left < 0 || right <= left {
		return procStat{}, errors.New("invalid proc stat")
	}
	p := procStat{name: data[left+1 : right]}
	rest := strings.Fields(data[right+1:])
	if len(rest) < 22 {
		return procStat{}, errors.New("short proc stat")
	}
	p.state = rest[0]
	var err error
	parse := func(idx int) uint64 {
		if err != nil {
			return 0
		}
		var v uint64
		v, err = strconv.ParseUint(rest[idx], 10, 64)
		return v
	}
	p.utime = parse(11)
	p.stime = parse(12)
	threads := parse(17)
	p.startTicks = parse(19)
	p.rssPages = parse(21)
	if err != nil {
		return procStat{}, err
	}
	p.threads = int(threads)
	return p, nil
}

// serviceFromCgroup extracts the innermost .service unit from a
// /proc/<pid>/cgroup file. Non-systemd processes return "".
func serviceFromCgroup(data string) string {
	best := ""
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimRight(line, "\r")
		i := strings.LastIndexByte(line, ':')
		if i < 0 {
			continue
		}
		for _, seg := range strings.Split(line[i+1:], "/") {
			if strings.HasSuffix(seg, ".service") && seg != ".service" {
				best = seg
			}
		}
	}
	return best
}
