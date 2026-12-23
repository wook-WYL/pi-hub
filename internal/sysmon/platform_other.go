//go:build !linux

package sysmon

import "github.com/wook-WYL/pi-hub/internal/model"

// The device agent runs on Linux. This stub keeps the package and the
// agent's HTTP tests building on Windows/macOS; it reports an empty
// snapshot rather than fabricating readings.
type otherPlatform struct{}

func newPlatform() platform { return otherPlatform{} }

func (otherPlatform) sample() sampleResult {
	return sampleResult{
		snapshot: model.MetricsSnapshot{
			CPU:     model.CPUMetrics{PerCore: []float64{}},
			Network: []model.NetworkMetrics{},
		},
		processes: []model.ProcessInfo{},
	}
}
