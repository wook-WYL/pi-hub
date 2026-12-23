//go:build linux

package sysmon

import (
	"math"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/wook-WYL/pi-hub/internal/model"
)

type procTick struct {
	ticks      uint64
	startTicks uint64
}

type netCounters struct {
	rx uint64
	tx uint64
}

type linuxPlatform struct {
	prevCPUValid bool
	prevCPU      cpuTimes
	prevCores    []cpuTimes
	prevProc     map[int]procTick
	prevProcAt   time.Time
	prevNet      map[string]netCounters
	prevNetAt    time.Time
	prevDisk     map[string]diskIO
	prevDiskAt   time.Time
}

func newPlatform() platform {
	return &linuxPlatform{prevProc: map[int]procTick{}, prevNet: map[string]netCounters{}, prevDisk: map[string]diskIO{}}
}

func round2(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*100) / 100
}

func (p *linuxPlatform) sample() sampleResult {
	now := time.Now()
	statData, _ := os.ReadFile("/proc/stat")
	statText := string(statData)
	allCPU, coreCPU, cpuErr := parseCPUTimes(statText)
	var cpu model.CPUMetrics
	if cpuErr == nil {
		if p.prevCPUValid {
			cpu.Percent = round2(cpuUsagePercent(p.prevCPU, allCPU))
			cpu.PerCore = make([]float64, len(coreCPU))
			for i := range coreCPU {
				if i < len(p.prevCores) {
					cpu.PerCore[i] = round2(cpuUsagePercent(p.prevCores[i], coreCPU[i]))
				}
			}
		} else {
			cpu.PerCore = make([]float64, len(coreCPU))
		}
		p.prevCPU, p.prevCores, p.prevCPUValid = allCPU, coreCPU, true
	} else {
		cpu.PerCore = []float64{}
	}
	loadData, _ := os.ReadFile("/proc/loadavg")
	cpu.Load1, cpu.Load5, cpu.Load15 = parseLoadavg(string(loadData))
	upData, _ := os.ReadFile("/proc/uptime")
	uptime := parseFirstFloat(string(upData))
	cpu.TemperatureC = readTemperature()
	cpu.FrequencyMHz = readCPUFrequencyMHz()

	memData, _ := os.ReadFile("/proc/meminfo")
	mi := parseMeminfo(string(memData))
	mem := model.MemoryMetrics{
		TotalBytes: mi.total, AvailableBytes: mi.available, FreeBytes: mi.free,
		BuffersBytes: mi.buffers, CachedBytes: mi.cached,
		SwapTotalBytes: mi.swapTotal,
	}
	if mi.total >= mi.available {
		mem.UsedBytes = mi.total - mi.available
	}
	if mi.total > 0 {
		mem.Percent = round2(float64(mem.UsedBytes) * 100 / float64(mi.total))
	}
	if mi.swapTotal >= mi.swapFree {
		mem.SwapUsedBytes = mi.swapTotal - mi.swapFree
	}
	if mi.swapTotal > 0 {
		mem.SwapPercent = round2(float64(mem.SwapUsedBytes) * 100 / float64(mi.swapTotal))
	}

	disk := readDiskUsage()

	// Whole-device disk I/O rates.
	whole := readWholeBlockDevices()
	dsData, _ := os.ReadFile("/proc/diskstats")
	curDisk := parseDiskstats(string(dsData), whole)
	if !p.prevDiskAt.IsZero() {
		if secs := now.Sub(p.prevDiskAt).Seconds(); secs > 0 {
			var rdDelta, wrDelta uint64
			for name, cur := range curDisk {
				prev, ok := p.prevDisk[name]
				if !ok {
					continue
				}
				if cur.readBytes >= prev.readBytes {
					rdDelta += cur.readBytes - prev.readBytes
				}
				if cur.writeBytes >= prev.writeBytes {
					wrDelta += cur.writeBytes - prev.writeBytes
				}
			}
			disk.ReadBytesPerSec = round2(float64(rdDelta) / secs)
			disk.WriteBytesPerSec = round2(float64(wrDelta) / secs)
		}
	}
	p.prevDisk, p.prevDiskAt = curDisk, now

	// Per-interface byte rates (sysfs counters are monotonic).
	curNet := map[string]netCounters{}
	netMetrics := make([]model.NetworkMetrics, 0, 2)
	entries, _ := os.ReadDir("/sys/class/net")
	for _, e := range entries {
		name := e.Name()
		if name == "lo" {
			continue
		}
		rx, err1 := readUintFile(filepath.Join("/sys/class/net", name, "statistics/rx_bytes"))
		tx, err2 := readUintFile(filepath.Join("/sys/class/net", name, "statistics/tx_bytes"))
		if err1 != nil || err2 != nil {
			continue
		}
		curNet[name] = netCounters{rx: rx, tx: tx}
		n := model.NetworkMetrics{Name: name}
		if ifc, err := net.InterfaceByName(name); err == nil {
			n.Up = ifc.Flags&net.FlagUp != 0
			addrs, _ := ifc.Addrs()
			for _, a := range addrs {
				if ipnet, ok := a.(*net.IPNet); ok {
					if ip4 := ipnet.IP.To4(); ip4 != nil {
						n.IPv4 = append(n.IPv4, ip4.String())
					}
				}
			}
			sort.Strings(n.IPv4)
		}
		if prev, ok := p.prevNet[name]; ok && !p.prevNetAt.IsZero() {
			if secs := now.Sub(p.prevNetAt).Seconds(); secs > 0 {
				if rx >= prev.rx {
					n.RxBytesPerSec = round2(float64(rx-prev.rx) / secs)
				}
				if tx >= prev.tx {
					n.TxBytesPerSec = round2(float64(tx-prev.tx) / secs)
				}
			}
		}
		netMetrics = append(netMetrics, n)
	}
	sort.Slice(netMetrics, func(i, j int) bool { return netMetrics[i].Name < netMetrics[j].Name })
	p.prevNet, p.prevNetAt = curNet, now

	procs, window := p.collectProcesses(now, mi.total, parseBootTime(statText))
	snap := model.MetricsSnapshot{
		Timestamp: now.Unix(), UptimeSeconds: uptime, ProcessCount: len(procs),
		CPU: cpu, Memory: mem, Disk: disk, Network: netMetrics,
	}
	return sampleResult{snapshot: snap, processes: procs, window: window}
}

func (p *linuxPlatform) collectProcesses(now time.Time, totalMem uint64, btime int64) ([]model.ProcessInfo, time.Duration) {
	prevSecs := 0.0
	if !p.prevProcAt.IsZero() {
		prevSecs = now.Sub(p.prevProcAt).Seconds()
	}
	newPrev := make(map[int]procTick)
	procs := []model.ProcessInfo{}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return procs, 0
	}
	pageSize := uint64(os.Getpagesize())
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		base := filepath.Join("/proc", e.Name())
		statData, err := os.ReadFile(filepath.Join(base, "stat"))
		if err != nil {
			continue
		}
		ps, err := parseProcPidStat(string(statData))
		if err != nil {
			continue
		}
		cmdline, _ := os.ReadFile(filepath.Join(base, "cmdline"))
		exePath, _ := os.Readlink(filepath.Join(base, "exe"))
		if len(cmdline) == 0 && exePath == "" {
			continue // kernel thread
		}
		exe := ""
		if exePath != "" {
			exe = filepath.Base(exePath)
		}
		svc := ""
		if cg, err := os.ReadFile(filepath.Join(base, "cgroup")); err == nil {
			svc = serviceFromCgroup(string(cg))
		}
		rss := ps.rssPages * pageSize
		memPct := 0.0
		if totalMem > 0 {
			memPct = float64(rss) * 100 / float64(totalMem)
		}
		cpuPct := 0.0
		ticks := ps.utime + ps.stime
		if prev, ok := p.prevProc[pid]; ok && prev.startTicks == ps.startTicks && prevSecs > 0 && ticks >= prev.ticks {
			// Linux USER_HZ is 100 on the supported Linux architectures.
			cpuPct = float64(ticks-prev.ticks) / 100 / prevSecs * 100
		}
		newPrev[pid] = procTick{ticks: ticks, startTicks: ps.startTicks}
		startUnix := int64(0)
		uptime := int64(0)
		if btime > 0 {
			startUnix = btime + int64(ps.startTicks/100)
			if now.Unix() > startUnix {
				uptime = now.Unix() - startUnix
			}
		}
		procs = append(procs, model.ProcessInfo{
			PID: pid, Name: ps.name, Exe: exe, Service: svc, State: ps.state,
			CPUPercent: round2(cpuPct), MemoryBytes: rss, MemoryPercent: round2(memPct),
			Threads: ps.threads, StartedAt: startUnix, UptimeSeconds: uptime,
		})
	}
	p.prevProc = newPrev
	p.prevProcAt = now
	return procs, time.Duration(prevSecs * float64(time.Second))
}

func readUintFile(path string) (uint64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
}

func readTemperature() *float64 {
	paths, _ := filepath.Glob("/sys/class/thermal/thermal_zone*/temp")
	sort.Strings(paths)
	// Prefer a zone whose type looks like CPU/SoC; fall back to the first
	// readable, sane sensor.
	for _, p := range paths {
		dir := filepath.Dir(p)
		typ, _ := os.ReadFile(filepath.Join(dir, "type"))
		t := strings.ToLower(strings.TrimSpace(string(typ)))
		if !strings.Contains(t, "cpu") && !strings.Contains(t, "soc") && !strings.Contains(t, "x86_pkg") {
			continue
		}
		raw, err := os.ReadFile(p)
		if err == nil {
			if v, ok := parseTemp(string(raw)); ok {
				return &v
			}
		}
	}
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if v, ok := parseTemp(string(raw)); ok {
			return &v
		}
	}
	return nil
}

func readCPUFrequencyMHz() float64 {
	files, _ := filepath.Glob("/sys/devices/system/cpu/cpu*/cpufreq/scaling_cur_freq")
	var sum float64
	n := 0
	for _, f := range files {
		v, err := readUintFile(f)
		if err == nil && v > 0 {
			sum += float64(v) / 1000 // kHz -> MHz
			n++
		}
	}
	if n > 0 {
		return round2(sum / float64(n))
	}
	if b, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		return round2(parseCPUFrequencyMHz(string(b)))
	}
	return 0
}

func readWholeBlockDevices() map[string]bool {
	out := map[string]bool{}
	entries, err := os.ReadDir("/sys/block")
	if err != nil {
		return out
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, "loop") || strings.HasPrefix(name, "ram") || strings.HasPrefix(name, "zram") {
			continue
		}
		out[name] = true
	}
	return out
}

func readDiskUsage() model.DiskMetrics {
	d := model.DiskMetrics{Path: "/"}
	var st syscall.Statfs_t
	if err := syscall.Statfs("/", &st); err != nil || st.Bsize <= 0 {
		return d
	}
	bsize := uint64(st.Bsize)
	total := st.Blocks * bsize
	free := st.Bfree * bsize
	avail := st.Bavail * bsize
	used := uint64(0)
	if total >= free {
		used = total - free
	}
	d.TotalBytes, d.FreeBytes, d.UsedBytes = total, avail, used
	if used+avail > 0 {
		d.Percent = round2(float64(used) * 100 / float64(used+avail))
	}
	return d
}
