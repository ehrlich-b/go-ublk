package ublk

import (
	"fmt"
	"sync/atomic"
	"time"
)

// LatencyBuckets defines the latency histogram buckets in nanoseconds.
// Buckets cover from 1us to 10s with logarithmic spacing.
var LatencyBuckets = []uint64{
	1_000,          // 1us
	10_000,         // 10us
	100_000,        // 100us
	1_000_000,      // 1ms
	10_000_000,     // 10ms
	100_000_000,    // 100ms
	1_000_000_000,  // 1s
	10_000_000_000, // 10s
}

// numLatencyBuckets must match len(LatencyBuckets) - verified at init time
const numLatencyBuckets = 8

func init() {
	if len(LatencyBuckets) != numLatencyBuckets {
		panic(fmt.Sprintf("numLatencyBuckets (%d) does not match len(LatencyBuckets) (%d)", numLatencyBuckets, len(LatencyBuckets)))
	}
}

// Metrics tracks performance and operational statistics for ublk devices
type Metrics struct {
	// I/O operation counters
	ReadOps        atomic.Uint64 // Total read operations
	WriteOps       atomic.Uint64 // Total data write operations
	WriteZeroesOps atomic.Uint64 // Total write-zeroes operations
	DiscardOps     atomic.Uint64 // Total discard operations
	FlushOps       atomic.Uint64 // Total flush operations

	// Byte counters
	ReadBytes        atomic.Uint64 // Total bytes read
	WriteBytes       atomic.Uint64 // Total bytes written through the data path
	WriteZeroesBytes atomic.Uint64 // Total bytes successfully zeroed
	DiscardBytes     atomic.Uint64 // Total bytes discarded

	// Error counters
	ReadErrors        atomic.Uint64 // Read operation errors
	WriteErrors       atomic.Uint64 // Data write operation errors
	WriteZeroesErrors atomic.Uint64 // Write-zeroes operation errors
	DiscardErrors     atomic.Uint64 // Discard operation errors
	FlushErrors       atomic.Uint64 // Flush operation errors

	// Queue statistics
	QueueDepthTotal atomic.Uint64 // Cumulative queue depth samples
	QueueDepthCount atomic.Uint64 // Number of queue depth measurements
	MaxQueueDepth   atomic.Uint32 // Maximum observed queue depth

	// Performance tracking
	TotalLatencyNs atomic.Uint64 // Cumulative operation latency in nanoseconds
	OpCount        atomic.Uint64 // Total operations (for average latency calculation)

	// Latency histogram buckets (cumulative counts)
	// Each bucket[i] contains the count of operations with latency <= LatencyBuckets[i]
	LatencyBuckets [numLatencyBuckets]atomic.Uint64

	// Device lifecycle
	StartTime atomic.Int64 // Device start timestamp (UnixNano)
	StopTime  atomic.Int64 // Device stop timestamp (UnixNano)
}

// NewMetrics creates a new metrics instance
func NewMetrics() *Metrics {
	m := &Metrics{}
	m.StartTime.Store(time.Now().UnixNano())
	return m
}

// RecordRead records a read operation
func (m *Metrics) RecordRead(bytes uint64, latencyNs uint64, success bool) {
	m.ReadOps.Add(1)
	if success {
		m.ReadBytes.Add(bytes)
	} else {
		m.ReadErrors.Add(1)
	}
	m.recordLatency(latencyNs)
}

// RecordWrite records a write operation
func (m *Metrics) RecordWrite(bytes uint64, latencyNs uint64, success bool) {
	m.WriteOps.Add(1)
	if success {
		m.WriteBytes.Add(bytes)
	} else {
		m.WriteErrors.Add(1)
	}
	m.recordLatency(latencyNs)
}

// RecordWriteZeroes records a write-zeroes operation. Bytes count successful requests only.
func (m *Metrics) RecordWriteZeroes(bytes uint64, latencyNs uint64, success bool) {
	m.WriteZeroesOps.Add(1)
	if success {
		m.WriteZeroesBytes.Add(bytes)
	} else {
		m.WriteZeroesErrors.Add(1)
	}
	m.recordLatency(latencyNs)
}

// RecordDiscard records a discard operation
func (m *Metrics) RecordDiscard(bytes uint64, latencyNs uint64, success bool) {
	m.DiscardOps.Add(1)
	if success {
		m.DiscardBytes.Add(bytes)
	} else {
		m.DiscardErrors.Add(1)
	}
	m.recordLatency(latencyNs)
}

// RecordFlush records a flush operation
func (m *Metrics) RecordFlush(latencyNs uint64, success bool) {
	m.FlushOps.Add(1)
	if !success {
		m.FlushErrors.Add(1)
	}
	m.recordLatency(latencyNs)
}

// RecordQueueDepth records current queue depth for statistics
func (m *Metrics) RecordQueueDepth(depth uint32) {
	m.QueueDepthTotal.Add(uint64(depth))
	m.QueueDepthCount.Add(1)

	// Update max queue depth atomically
	for {
		current := m.MaxQueueDepth.Load()
		if depth <= current {
			break
		}
		if m.MaxQueueDepth.CompareAndSwap(current, depth) {
			break
		}
	}
}

// recordLatency records operation latency and updates histogram
func (m *Metrics) recordLatency(latencyNs uint64) {
	m.TotalLatencyNs.Add(latencyNs)
	m.OpCount.Add(1)

	// Update histogram buckets (cumulative)
	for i, bucket := range LatencyBuckets {
		if latencyNs <= bucket {
			m.LatencyBuckets[i].Add(1)
		}
	}
}

// Stop marks the device as stopped, retaining the first stop time until Reset.
func (m *Metrics) Stop() {
	m.StopTime.CompareAndSwap(0, time.Now().UnixNano())
}

// MetricsSnapshot is a point-in-time view of metrics. WriteZeroesOps,
// WriteZeroesBytes, and WriteZeroesErrors count zeroing separately from writes.
type MetricsSnapshot struct {
	// I/O operations
	ReadOps        uint64
	WriteOps       uint64
	WriteZeroesOps uint64
	DiscardOps     uint64
	FlushOps       uint64

	// Bytes transferred
	ReadBytes        uint64
	WriteBytes       uint64
	WriteZeroesBytes uint64
	DiscardBytes     uint64

	// Error counts
	ReadErrors        uint64
	WriteErrors       uint64
	WriteZeroesErrors uint64
	DiscardErrors     uint64
	FlushErrors       uint64

	// Queue statistics
	AvgQueueDepth float64
	MaxQueueDepth uint32

	// Performance
	AvgLatencyNs uint64
	UptimeNs     uint64

	// Latency percentiles (in nanoseconds)
	LatencyP50Ns  uint64 // 50th percentile (median)
	LatencyP99Ns  uint64 // 99th percentile
	LatencyP999Ns uint64 // 99.9th percentile

	// Histogram bucket counts (cumulative)
	LatencyHistogram [numLatencyBuckets]uint64

	// Computed statistics
	ReadIOPS       float64 // Operations per second
	WriteIOPS      float64
	ReadBandwidth  float64 // Bytes per second
	WriteBandwidth float64
	TotalOps       uint64
	TotalBytes     uint64
	ErrorRate      float64 // Percentage of failed operations
}

// saturatingTotal sums independently loaded counters without wrapping.
func saturatingTotal(values ...uint64) uint64 {
	var total uint64
	for _, value := range values {
		if value > ^uint64(0)-total {
			return ^uint64(0)
		}
		total += value
	}
	return total
}

// Snapshot creates a point-in-time snapshot of metrics
func (m *Metrics) Snapshot() MetricsSnapshot {
	snap := MetricsSnapshot{
		ReadOps:           m.ReadOps.Load(),
		WriteOps:          m.WriteOps.Load(),
		WriteZeroesOps:    m.WriteZeroesOps.Load(),
		DiscardOps:        m.DiscardOps.Load(),
		FlushOps:          m.FlushOps.Load(),
		ReadBytes:         m.ReadBytes.Load(),
		WriteBytes:        m.WriteBytes.Load(),
		WriteZeroesBytes:  m.WriteZeroesBytes.Load(),
		DiscardBytes:      m.DiscardBytes.Load(),
		ReadErrors:        m.ReadErrors.Load(),
		WriteErrors:       m.WriteErrors.Load(),
		WriteZeroesErrors: m.WriteZeroesErrors.Load(),
		DiscardErrors:     m.DiscardErrors.Load(),
		FlushErrors:       m.FlushErrors.Load(),
		MaxQueueDepth:     m.MaxQueueDepth.Load(),
	}

	// Calculate derived statistics
	snap.TotalOps = saturatingTotal(snap.ReadOps, snap.WriteOps, snap.WriteZeroesOps, snap.DiscardOps, snap.FlushOps)
	snap.TotalBytes = saturatingTotal(snap.ReadBytes, snap.WriteBytes, snap.WriteZeroesBytes, snap.DiscardBytes)

	// Calculate average queue depth
	queueDepthTotal := m.QueueDepthTotal.Load()
	queueDepthCount := m.QueueDepthCount.Load()
	if queueDepthCount > 0 {
		// Independent loads can span records or Reset; bound only the derived value.
		snap.AvgQueueDepth = min(float64(queueDepthTotal)/float64(queueDepthCount), float64(snap.MaxQueueDepth))
	}

	// Calculate average latency
	totalLatencyNs := m.TotalLatencyNs.Load()
	opCount := m.OpCount.Load()
	if opCount > 0 {
		snap.AvgLatencyNs = totalLatencyNs / opCount
	}

	// Calculate uptime
	startTime := m.StartTime.Load()
	stopTime := m.StopTime.Load()
	endTime := stopTime
	if endTime <= 0 {
		endTime = time.Now().UnixNano()
	}
	if startTime > 0 && endTime > startTime {
		snap.UptimeNs = uint64(endTime) - uint64(startTime)
	}

	// Calculate rates (operations and bandwidth per second)
	if snap.UptimeNs > 0 {
		uptimeSeconds := float64(snap.UptimeNs) / 1e9
		snap.ReadIOPS = float64(snap.ReadOps) / uptimeSeconds
		snap.WriteIOPS = float64(snap.WriteOps) / uptimeSeconds
		snap.ReadBandwidth = float64(snap.ReadBytes) / uptimeSeconds
		snap.WriteBandwidth = float64(snap.WriteBytes) / uptimeSeconds
	}

	// Loads can span records or Reset. Bound each locally observed error count
	// by its operation count without changing the exported raw counters. Sum in
	// floating point so totals across operation types cannot wrap uint64.
	ops := [5]uint64{snap.ReadOps, snap.WriteOps, snap.WriteZeroesOps, snap.DiscardOps, snap.FlushOps}
	errors := [5]uint64{snap.ReadErrors, snap.WriteErrors, snap.WriteZeroesErrors, snap.DiscardErrors, snap.FlushErrors}
	var totalOps, totalErrors float64
	for i, count := range ops {
		totalOps += float64(count)
		errors[i] = min(errors[i], count)
		totalErrors += float64(errors[i])
	}
	if totalOps > 0 {
		snap.ErrorRate = totalErrors / totalOps * 100.0
	}

	// Copy histogram bucket counts
	for i := 0; i < numLatencyBuckets; i++ {
		snap.LatencyHistogram[i] = m.LatencyBuckets[i].Load()
	}

	// Calculate percentiles from histogram
	if opCount > 0 {
		histogram := boundedLatencyHistogram(snap.LatencyHistogram, opCount)
		snap.LatencyP50Ns = percentileFromHistogram(histogram, opCount, 0.50)
		snap.LatencyP99Ns = percentileFromHistogram(histogram, opCount, 0.99)
		snap.LatencyP999Ns = percentileFromHistogram(histogram, opCount, 0.999)
	}

	return snap
}

// calculatePercentile estimates the latency at the given percentile (0.0-1.0)
// using linear interpolation between histogram buckets.
func (m *Metrics) calculatePercentile(percentile float64) uint64 {
	totalOps := m.OpCount.Load()
	var histogram [numLatencyBuckets]uint64
	for i := range histogram {
		histogram[i] = m.LatencyBuckets[i].Load()
	}
	return percentileFromHistogram(boundedLatencyHistogram(histogram, totalOps), totalOps, percentile)
}

// Loads can span writes or Reset. Clamp the local cumulative counts to the
// observed operation count and make them monotone before interpolating.
func boundedLatencyHistogram(histogram [numLatencyBuckets]uint64, totalOps uint64) [numLatencyBuckets]uint64 {
	var previous uint64
	for i, count := range histogram {
		if count > totalOps {
			count = totalOps
		}
		if count < previous {
			count = previous
		}
		histogram[i] = count
		previous = count
	}
	return histogram
}

func percentileFromHistogram(histogram [numLatencyBuckets]uint64, totalOps uint64, percentile float64) uint64 {
	if totalOps == 0 {
		return 0
	}

	// Keep the truncated rank within the observations, including for small
	// samples where truncation would otherwise select an empty bucket.
	var targetCount uint64
	if percentile >= 1 {
		targetCount = totalOps
	} else if percentile > 0 {
		targetCount = uint64(float64(totalOps) * percentile)
	}
	if percentile > 0 && targetCount == 0 {
		targetCount = 1
	} else if targetCount > totalOps {
		targetCount = totalOps
	}

	// Find the bucket containing the target percentile
	prevBucket := uint64(0)
	for i, bucket := range LatencyBuckets {
		bucketCount := histogram[i]
		if bucketCount >= targetCount {
			// Linear interpolation within bucket
			prevCount := uint64(0)
			if i > 0 {
				prevCount = histogram[i-1]
			}
			if bucketCount == prevCount {
				return bucket
			}
			// Interpolate between prevBucket and bucket
			fraction := float64(targetCount-prevCount) / float64(bucketCount-prevCount)
			return prevBucket + uint64(fraction*float64(bucket-prevBucket))
		}
		prevBucket = bucket
	}

	// If we get here, the latency exceeds all buckets
	return LatencyBuckets[numLatencyBuckets-1]
}

// Reset resets all metrics counters (useful for testing)
func (m *Metrics) Reset() {
	m.ReadOps.Store(0)
	m.WriteOps.Store(0)
	m.WriteZeroesOps.Store(0)
	m.DiscardOps.Store(0)
	m.FlushOps.Store(0)
	m.ReadBytes.Store(0)
	m.WriteBytes.Store(0)
	m.WriteZeroesBytes.Store(0)
	m.DiscardBytes.Store(0)
	m.ReadErrors.Store(0)
	m.WriteErrors.Store(0)
	m.WriteZeroesErrors.Store(0)
	m.DiscardErrors.Store(0)
	m.FlushErrors.Store(0)
	m.QueueDepthTotal.Store(0)
	m.QueueDepthCount.Store(0)
	m.MaxQueueDepth.Store(0)
	m.TotalLatencyNs.Store(0)
	m.OpCount.Store(0)
	for i := 0; i < numLatencyBuckets; i++ {
		m.LatencyBuckets[i].Store(0)
	}
	m.StartTime.Store(time.Now().UnixNano())
	m.StopTime.Store(0)
}

// Observer interface allows pluggable metrics collection
type Observer interface {
	// ObserveRead is called for each read operation
	ObserveRead(bytes uint64, latencyNs uint64, success bool)

	// ObserveWrite is called for each data write operation and, when the observer
	// does not implement WriteZeroesObserver, for each write-zeroes operation.
	ObserveWrite(bytes uint64, latencyNs uint64, success bool)

	// ObserveDiscard is called for each discard operation
	ObserveDiscard(bytes uint64, latencyNs uint64, success bool)

	// ObserveFlush is called for each flush operation
	ObserveFlush(latencyNs uint64, success bool)

	// ObserveQueueDepth is called periodically with current queue depth
	ObserveQueueDepth(depth uint32)
}

// WriteZeroesObserver optionally receives write-zeroes events from the Backend adapter.
// Observers without this hook receive those events through ObserveWrite instead.
type WriteZeroesObserver interface {
	ObserveWriteZeroes(bytes uint64, latencyNs uint64, success bool)
}

// NoOpObserver is a no-op implementation of Observer
type NoOpObserver struct{}

// NonBlocking permits automatic inline dispatch with this observer.
func (NoOpObserver) NonBlocking() bool { return true }

func (NoOpObserver) ObserveRead(uint64, uint64, bool)    {}
func (NoOpObserver) ObserveWrite(uint64, uint64, bool)   {}
func (NoOpObserver) ObserveDiscard(uint64, uint64, bool) {}
func (NoOpObserver) ObserveFlush(uint64, bool)           {}
func (NoOpObserver) ObserveQueueDepth(uint32)            {}

// MetricsObserver implements Observer using the built-in Metrics
type MetricsObserver struct {
	metrics *Metrics
}

// NonBlocking permits automatic inline dispatch; recording uses only atomics.
func (*MetricsObserver) NonBlocking() bool { return true }

// NewMetricsObserver creates an observer that records to the given metrics
func NewMetricsObserver(m *Metrics) *MetricsObserver {
	return &MetricsObserver{metrics: m}
}

func (o *MetricsObserver) ObserveRead(bytes uint64, latencyNs uint64, success bool) {
	o.metrics.RecordRead(bytes, latencyNs, success)
}

func (o *MetricsObserver) ObserveWrite(bytes uint64, latencyNs uint64, success bool) {
	o.metrics.RecordWrite(bytes, latencyNs, success)
}

func (o *MetricsObserver) ObserveWriteZeroes(bytes uint64, latencyNs uint64, success bool) {
	o.metrics.RecordWriteZeroes(bytes, latencyNs, success)
}

func (o *MetricsObserver) ObserveDiscard(bytes uint64, latencyNs uint64, success bool) {
	o.metrics.RecordDiscard(bytes, latencyNs, success)
}

func (o *MetricsObserver) ObserveFlush(latencyNs uint64, success bool) {
	o.metrics.RecordFlush(latencyNs, success)
}

func (o *MetricsObserver) ObserveQueueDepth(depth uint32) {
	o.metrics.RecordQueueDepth(depth)
}

// Compile-time interface check
var _ Observer = (*MetricsObserver)(nil)
var _ Observer = (*NoOpObserver)(nil)

var _ WriteZeroesObserver = (*MetricsObserver)(nil)
