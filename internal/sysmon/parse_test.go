package sysmon

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/wook-WYL/pi-hub/internal/model"
)

func almostEqual(a, b float64) bool { return math.Abs(a-b) < 0.01 }

func TestParseCPUTimesAndUsage(t *testing.T) {
	data := "cpu  100 0 50 850 0 0 0 0 0 0\n" +
		"cpu0 60 0 20 420 0 0 0 0 0 0\n" +
		"cpu1 40 0 30 430 0 0 0 0 0 0\n"
	all, cores, err := parseCPUTimes(data)
	if err != nil {
		t.Fatal(err)
	}
	if all.total != 1000 || all.idle != 850 || len(cores) != 2 || cores[1].total != 500 {
		t.Fatalf("parsed: %+v cores=%+v", all, cores)
	}
	// 1000 -> 1200 total (+200), idle 850 -> 900 (+50): usage = 75%.
	cur := cpuTimes{total: 1200, idle: 900}
	if got := cpuUsagePercent(all, cur); !almostEqual(got, 75) {
		t.Fatalf("usage = %v, want 75", got)
	}
	if got := cpuUsagePercent(cur, all); got != 0 {
		t.Fatalf("reversed counters should give 0, got %v", got)
	}
}

func TestParseMeminfo(t *testing.T) {
	data := "MemTotal:        8000000 kB\n" +
		"MemFree:          500000 kB\n" +
		"MemAvailable:    3000000 kB\n" +
		"Buffers:          100000 kB\n" +
		"Cached:          1500000 kB\n" +
		"SwapTotal:       1000000 kB\n" +
		"SwapFree:         400000 kB\n"
	m := parseMeminfo(data)
	if m.total != 8000000*1024 || m.available != 3000000*1024 || m.swapTotal-m.swapFree != 600000*1024 {
		t.Fatalf("meminfo: %+v", m)
	}
	// Older kernels: no MemAvailable -> free+buffers+cached, capped to total.
	old := parseMeminfo("MemTotal: 1000 kB\nMemFree: 600 kB\nBuffers: 100 kB\nCached: 500 kB\n")
	if old.available != 1000*1024 {
		t.Fatalf("fallback available = %d, want total", old.available)
	}
}

func TestParseProcPidStatWithParentheses(t *testing.T) {
	line := "1234 (my (weird) proc) S 1 2 3 4 5 6 0 0 0 0 100 200 0 0 20 0 5 0 4242 1024 64 0 0 0\n"
	p, err := parseProcPidStat(line)
	if err != nil {
		t.Fatal(err)
	}
	if p.name != "my (weird) proc" || p.state != "S" || p.utime != 100 || p.stime != 200 ||
		p.threads != 5 || p.startTicks != 4242 || p.rssPages != 64 {
		t.Fatalf("proc stat: %+v", p)
	}
	if _, err := parseProcPidStat("bad"); err == nil {
		t.Fatal("invalid stat should fail")
	}
}

func TestParseDiskstatsAndCgroupService(t *testing.T) {
	data := " 179 0 mmcblk0 100 0 2048 0 50 0 4096 0 0 0 0 0 0 0 0 0 0 0\n" +
		" 179 1 mmcblk0p1 10 0 100 0 5 0 200 0 0 0 0 0 0 0 0 0 0 0\n" +
		" 8 0 sda 1 2 3 4 5 6 7 8 9 10 11 12\n"
	got := parseDiskstats(data, map[string]bool{"mmcblk0": true, "sda": true})
	if len(got) != 2 {
		t.Fatalf("diskstats included partitions: %+v", got)
	}
	if got["mmcblk0"].readBytes != 2048*512 || got["mmcblk0"].writeBytes != 4096*512 {
		t.Fatalf("mmcblk0 io: %+v", got["mmcblk0"])
	}
	if got := serviceFromCgroup("0::/system.slice/ssh.service\n"); got != "ssh.service" {
		t.Fatalf("service = %q", got)
	}
	if got := serviceFromCgroup("0::/user.slice/user-1000.slice/user@1000.service/app.slice/foo.service\n"); got != "foo.service" {
		t.Fatalf("nested service = %q", got)
	}
	if got := serviceFromCgroup("0::/\n"); got != "" {
		t.Fatalf("unexpected service %q", got)
	}
}

func TestParseHelpers(t *testing.T) {
	if l1, l5, l15 := parseLoadavg("0.15 0.42 0.77 1/123 456\n"); l1 != 0.15 || l5 != 0.42 || l15 != 0.77 {
		t.Fatalf("loadavg: %v %v %v", l1, l5, l15)
	}
	if got := parseBootTime("cpu 1 2 3\nbtime 1700000000\n"); got != 1700000000 {
		t.Fatalf("btime = %d", got)
	}
	if v, ok := parseTemp("48000"); !ok || v != 48 {
		t.Fatalf("millidegree temp = %v %v", v, ok)
	}
	if _, ok := parseTemp("999999"); ok {
		t.Fatal("out-of-range temperature accepted")
	}
	if got := parseCPUFrequencyMHz("processor : 0\ncpu MHz : 2400.5\nprocessor : 1\ncpu MHz : 1800.5\n"); !almostEqual(got, 2100.5) {
		t.Fatalf("cpuinfo MHz = %v", got)
	}
}

type fakePlatform struct {
	results []sampleResult
	idx     int
}

func (f *fakePlatform) sample() sampleResult {
	if f.idx >= len(f.results) {
		return f.results[len(f.results)-1]
	}
	r := f.results[f.idx]
	f.idx++
	return r
}

func TestCollectorHistoryBriefAndProcessPaging(t *testing.T) {
	now := time.Now().Unix()
	temp := 47.5
	fake := &fakePlatform{results: []sampleResult{
		{
			snapshot: model.MetricsSnapshot{
				Timestamp: now - 3600, CPU: model.CPUMetrics{Percent: 5, TemperatureC: &temp},
				Memory: model.MemoryMetrics{Percent: 33}, Disk: model.DiskMetrics{Percent: 44, ReadBytesPerSec: 100},
				Network: []model.NetworkMetrics{{Name: "eth0", RxBytesPerSec: 100, TxBytesPerSec: 50}},
			},
			processes: []model.ProcessInfo{
				{PID: 1, Name: "systemd", MemoryBytes: 10, CPUPercent: 1},
				{PID: 10, Name: "python3", Exe: "python3.11", Service: "my.service", MemoryBytes: 50, CPUPercent: 20.5},
				{PID: 20, Name: "sshd", Service: "ssh.service", MemoryBytes: 20, CPUPercent: 3},
			},
			window: 2 * time.Second,
		},
		{
			snapshot: model.MetricsSnapshot{
				Timestamp: now, CPU: model.CPUMetrics{Percent: 12, TemperatureC: &temp},
				Memory: model.MemoryMetrics{Percent: 34}, Disk: model.DiskMetrics{Percent: 45, ReadBytesPerSec: 200},
				Network: []model.NetworkMetrics{{Name: "eth0", RxBytesPerSec: 300, TxBytesPerSec: 80}},
			},
			processes: []model.ProcessInfo{{PID: 99, Name: "new", CPUPercent: 0}},
		},
	}}
	c := newCollectorWithPlatform(fake)
	c.Sample()
	if got := c.Brief(); got == nil || got.CPUPercent != 5 || got.DiskPercent != 44 || got.TemperatureC == nil || *got.TemperatureC != 47.5 {
		t.Fatalf("brief = %+v", got)
	}
	c.Sample()
	if b := c.Brief(); b.CPUPercent != 12 || b.MemoryPercent != 34 {
		t.Fatalf("latest brief = %+v", b)
	}
	h := c.History(10)
	if len(h.Points) != 1 || h.Points[0].CPUPercent != 12 || h.Points[0].NetworkRxBytesPerSec != 300 || h.IntervalMS != 2000 || h.MaxMinutes != 10 {
		t.Fatalf("history = %+v", h)
	}
	if p := c.Processes("cpu", 30, 0, ""); p.Total != 1 {
		t.Fatalf("process snapshot should be latest: %+v", p)
	}
	// Swap in the rich process sample for sort/filter/paging checks.
	c.mu.Lock()
	c.procs = fake.results[0].processes
	c.procWinMS = 2000
	c.mu.Unlock()
	p := c.Processes("cpu", 2, 0, "")
	if p.Total != 3 || len(p.Processes) != 2 || p.Processes[0].PID != 10 || p.Processes[1].PID != 20 {
		t.Fatalf("cpu sort/page: %+v", p)
	}
	p = c.Processes("mem", 10, 0, "SSH")
	if p.Total != 1 || p.Processes[0].PID != 20 {
		t.Fatalf("query by service failed: %+v", p)
	}
	p = c.Processes("cpu", 10, 0, "my.service")
	if p.Total != 1 || p.Processes[0].PID != 10 {
		t.Fatalf("query by service unit failed: %+v", p)
	}
	if p := c.Processes("cpu", 10, 100, ""); p.Total != 3 || len(p.Processes) != 0 {
		t.Fatalf("offset beyond end: %+v", p)
	}
}

func TestServiceFromCgroupWindowsLineEndings(t *testing.T) {
	if got := serviceFromCgroup(strings.Join([]string{"0::/system.slice/pi-agent.service"}, "\r\n")); got != "pi-agent.service" {
		t.Fatalf("crlf service = %q", got)
	}
}
