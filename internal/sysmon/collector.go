// Package sysmon collects read-only performance metrics and a process
// list for the device agent. On Linux it reads /proc and /sys directly;
// no shell commands or extra binaries are required.
package sysmon

import (
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wook-WYL/pi-hub/internal/model"
)

const (
	// SampleInterval is the agent collector cadence and browser poll cadence.
	SampleInterval = 2 * time.Second
	IntervalMS     = 2000
	MaxMinutes     = 10
	maxPoints      = MaxMinutes * 60 * 1000 / IntervalMS
)

type sampleResult struct {
	snapshot  model.MetricsSnapshot
	processes []model.ProcessInfo
	window    time.Duration
}

// platform is implemented per OS (real /proc collector on Linux, a
// zero-value stub elsewhere). Methods are called under Collector.mu.
type platform interface {
	sample() sampleResult
}

// Collector stores the latest sample, a small in-memory history ring,
// and the latest process snapshot.
type Collector struct {
	mu        sync.Mutex
	impl      platform
	latest    model.MetricsSnapshot
	have      bool
	history   []model.MetricsPoint
	procs     []model.ProcessInfo
	procTime  int64
	procWinMS int64
}

// NewCollector constructs the OS-specific collector. No goroutine is
// started; the agent drives Sample() on its sampler ticker.
func NewCollector() *Collector {
	return &Collector{impl: newPlatform()}
}

// newCollectorWithPlatform is used by unit tests to inject synthetic
// samples without touching /proc.
func newCollectorWithPlatform(p platform) *Collector {
	return &Collector{impl: p}
}

// Sample takes one sample and appends it to the 10-minute history ring.
func (c *Collector) Sample() model.MetricsSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.impl.sample()
	now := time.Now()
	if r.snapshot.Timestamp == 0 {
		r.snapshot.Timestamp = now.Unix()
	}
	if r.snapshot.CPU.PerCore == nil {
		r.snapshot.CPU.PerCore = []float64{}
	}
	if r.snapshot.Network == nil {
		r.snapshot.Network = []model.NetworkMetrics{}
	}
	if r.processes == nil {
		r.processes = []model.ProcessInfo{}
	}
	c.latest = r.snapshot
	c.have = true
	c.procs = r.processes
	c.procTime = r.snapshot.Timestamp
	c.procWinMS = r.window.Milliseconds()
	c.history = append(c.history, pointFromSnapshot(r.snapshot))
	if len(c.history) > maxPoints {
		c.history = append([]model.MetricsPoint(nil), c.history[len(c.history)-maxPoints:]...)
	}
	return c.latest
}

// Latest returns the most recent sample and whether one exists.
func (c *Collector) Latest() (model.MetricsSnapshot, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.latest, c.have
}

// Brief returns the compact card summary from the latest sample.
func (c *Collector) Brief() *model.MetricsBrief {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.have {
		return nil
	}
	b := &model.MetricsBrief{
		CPUPercent:    c.latest.CPU.Percent,
		MemoryPercent: c.latest.Memory.Percent,
		DiskPercent:   c.latest.Disk.Percent,
	}
	if c.latest.CPU.TemperatureC != nil {
		t := *c.latest.CPU.TemperatureC
		b.TemperatureC = &t
	}
	return b
}

// History returns points in the requested window (1..MaxMinutes).
func (c *Collector) History(minutes int) model.MetricsHistory {
	if minutes <= 0 {
		minutes = MaxMinutes
	}
	if minutes > MaxMinutes {
		minutes = MaxMinutes
	}
	cutoff := time.Now().Add(-time.Duration(minutes) * time.Minute).Unix()
	c.mu.Lock()
	defer c.mu.Unlock()
	points := make([]model.MetricsPoint, 0, len(c.history))
	for _, p := range c.history {
		if p.Timestamp >= cutoff {
			points = append(points, clonePoint(p))
		}
	}
	return model.MetricsHistory{IntervalMS: IntervalMS, MaxMinutes: MaxMinutes, Points: points}
}

func clonePoint(p model.MetricsPoint) model.MetricsPoint {
	if p.TemperatureC != nil {
		t := *p.TemperatureC
		p.TemperatureC = &t
	}
	return p
}

func pointFromSnapshot(s model.MetricsSnapshot) model.MetricsPoint {
	p := model.MetricsPoint{
		Timestamp:            s.Timestamp,
		CPUPercent:           s.CPU.Percent,
		MemoryPercent:        s.Memory.Percent,
		DiskReadBytesPerSec:  s.Disk.ReadBytesPerSec,
		DiskWriteBytesPerSec: s.Disk.WriteBytesPerSec,
	}
	if s.CPU.TemperatureC != nil {
		t := *s.CPU.TemperatureC
		p.TemperatureC = &t
	}
	for _, n := range s.Network {
		p.NetworkRxBytesPerSec += n.RxBytesPerSec
		p.NetworkTxBytesPerSec += n.TxBytesPerSec
	}
	p.NetworkRxBytesPerSec = math.Round(p.NetworkRxBytesPerSec*100) / 100
	p.NetworkTxBytesPerSec = math.Round(p.NetworkTxBytesPerSec*100) / 100
	return p
}

// Processes returns a sorted, filtered page of the latest process
// snapshot. Only names/executable basenames/service units are exposed;
// command-line arguments are intentionally never collected.
func (c *Collector) Processes(sortBy string, limit, offset int, query string) model.ProcessList {
	if sortBy != "mem" {
		sortBy = "cpu"
	}
	if limit <= 0 {
		limit = 30
	}
	if limit > 100 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	query = strings.ToLower(strings.TrimSpace(query))

	c.mu.Lock()
	all := make([]model.ProcessInfo, len(c.procs))
	copy(all, c.procs)
	out := model.ProcessList{Timestamp: c.procTime, SampleWindowMS: c.procWinMS}
	c.mu.Unlock()

	matches := make([]model.ProcessInfo, 0, len(all))
	for _, p := range all {
		if query != "" &&
			!strings.Contains(strings.ToLower(p.Name), query) &&
			!strings.Contains(strings.ToLower(p.Exe), query) &&
			!strings.Contains(strings.ToLower(p.Service), query) &&
			!strings.Contains(strconv.Itoa(p.PID), query) {
			continue
		}
		matches = append(matches, p)
	}
	sort.SliceStable(matches, func(i, j int) bool {
		a, b := matches[i], matches[j]
		if sortBy == "mem" {
			if a.MemoryBytes != b.MemoryBytes {
				return a.MemoryBytes > b.MemoryBytes
			}
			if a.CPUPercent != b.CPUPercent {
				return a.CPUPercent > b.CPUPercent
			}
		} else {
			if a.CPUPercent != b.CPUPercent {
				return a.CPUPercent > b.CPUPercent
			}
			if a.MemoryBytes != b.MemoryBytes {
				return a.MemoryBytes > b.MemoryBytes
			}
		}
		return a.PID < b.PID
	})
	out.Total = len(matches)
	if offset >= len(matches) {
		out.Processes = []model.ProcessInfo{}
		return out
	}
	end := offset + limit
	if end > len(matches) {
		end = len(matches)
	}
	out.Processes = matches[offset:end]
	return out
}
