package agent

import (
	"encoding/json"
	"slices"
	"time"
)

// StrataDecodeSample correlates a ready engine's generating state with the
// latest hardware snapshot Control exposes. Rates cover the device or host,
// not an individual request, and ObservedAt is the agent's read time.
type StrataDecodeSample struct {
	ObservedAt               int64    `json:"observedAt"`
	GPUUtilPercent           *float64 `json:"gpuUtilPercent,omitempty"`
	GPUPCIeRxMiBPerSecond    *float64 `json:"gpuPcieRxMiBPerSecond,omitempty"`
	HostDiskReadMiBPerSecond *float64 `json:"hostDiskReadMiBPerSecond,omitempty"`
}

type strataDecodeObservations struct {
	generation int
	samples    []StrataDecodeSample
}

func (o *strataDecodeObservations) observe(now time.Time, generation *int, rawLive, rawHardware json.RawMessage) []StrataDecodeSample {
	const limit = 12
	if generation == nil || *generation <= 0 {
		*o = strataDecodeObservations{}
		return nil
	}
	if o.generation != *generation {
		*o = strataDecodeObservations{generation: *generation}
	}
	at := now.UnixMilli()
	if len(o.samples) != 0 && at < o.samples[len(o.samples)-1].ObservedAt {
		o.samples = nil
	}
	first := 0
	for first < len(o.samples) && at-o.samples[first].ObservedAt > 45_000 {
		first++
	}
	o.samples = o.samples[first:]
	if len(o.samples) != 0 && at-o.samples[len(o.samples)-1].ObservedAt < 1000 {
		return slices.Clone(o.samples)
	}
	var live struct {
		State string `json:"state"`
	}
	var hardware struct {
		GPUUtil  json.RawMessage `json:"gpu_util"`
		PCIeRx   json.RawMessage `json:"gpu_pcie_rx_mb"`
		DiskRead json.RawMessage `json:"disk_read_mb"`
	}
	if json.Unmarshal(rawLive, &live) != nil || live.State != "generating" || json.Unmarshal(rawHardware, &hardware) != nil {
		return slices.Clone(o.samples)
	}
	sample := StrataDecodeSample{
		ObservedAt:               at,
		GPUUtilPercent:           strataDecodeReading(hardware.GPUUtil),
		GPUPCIeRxMiBPerSecond:    strataDecodeReading(hardware.PCIeRx),
		HostDiskReadMiBPerSecond: strataDecodeReading(hardware.DiskRead),
	}
	if sample.GPUUtilPercent != nil && *sample.GPUUtilPercent > 100 {
		sample.GPUUtilPercent = nil
	}
	if sample.GPUUtilPercent != nil || sample.GPUPCIeRxMiBPerSecond != nil || sample.HostDiskReadMiBPerSecond != nil {
		if len(o.samples) == limit {
			copy(o.samples, o.samples[1:])
			o.samples = o.samples[:limit-1]
		}
		o.samples = append(o.samples, sample)
	}
	return slices.Clone(o.samples)
}

func strataDecodeReading(raw json.RawMessage) *float64 {
	var value *float64
	if json.Unmarshal(raw, &value) != nil || value == nil || *value < 0 {
		return nil
	}
	return value
}
