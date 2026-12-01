package internal

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultProcStatPath    = "/proc/stat"
	defaultProcMeminfoPath = "/proc/meminfo"

	// Aggregate "cpu  " line in /proc/stat is ~52 bytes typical and at most
	// 215 bytes ("cpu  " + 10 * 20-digit uint64 fields + spaces + "\n").
	procStatReadSize = 256

	// MemTotal and MemAvailable appear in the first 3 lines (~84 bytes) of /proc/meminfo.
	procMeminfoReadSize = 512

	defaultGpuMetricsGlob = "/sys/class/drm/card*/device/gpu_metrics"

	// struct metrics_table_header (4 bytes):
	//   uint16 structure_size   (offset 0)
	//   uint8  format_revision  (offset 2) -> 3 for Strix Point / Strix Halo / Gorgon Point APUs
	//   uint8  content_revision (offset 3) -> 0 for v3_0
	gpuMetricsV3FormatRevision = 3

	// struct gpu_metrics_v3_0 field offsets (all uint16, naturally 2-byte aligned, no padding):
	//   offset 0..3:   common_header (4 bytes)
	//   offset 4..5:   temperature_gfx (uint16)
	//   offset 6..7:   temperature_soc (uint16)
	//   offset 8..39:  temperature_core[16] (16 * uint16 = 32 bytes)
	//   offset 40..41: temperature_skin (uint16)
	//   offset 42..43: average_gfx_activity (uint16, 0-100%)
	//   offset 44..45: average_vcn_activity (uint16, 0-100%)
	//   offset 46..61: average_ipu_activity[8] (8 * uint16 = 16 bytes, 0-100% per column)
	gpuMetricsV3GfxActivityOffset = 42
	gpuMetricsV3IpuActivityOffset = 46
	gpuMetricsV3IpuActivityCount  = 8
	gpuMetricsV3MinSize           = gpuMetricsV3IpuActivityOffset + gpuMetricsV3IpuActivityCount*2 // 62 bytes

	// SMU initializes unsupported/unpopulated uint16 metrics fields to 0xFFFF.
	gpuMetricsUnsupportedValue uint16 = 0xFFFF
)

// cpuStats stores the values from /proc/stat
type cpuStats struct {
	idle  uint64
	total uint64
}

// memStats stores the values from /proc/meminfo
type memStats struct {
	total     uint64
	available uint64
}

// parseMemStats parses memory stats from /proc/meminfo bytes line-by-line
func parseMemStats(data []byte) (memStats, error) {
	var stats memStats
	rem := data
	for len(rem) > 0 {
		var line []byte
		idx := bytes.IndexByte(rem, '\n')
		if idx >= 0 {
			line = rem[:idx]
			rem = rem[idx+1:]
		} else {
			line = rem
			rem = nil
		}

		if bytes.HasPrefix(line, []byte("MemTotal:")) {
			fields := strings.Fields(string(line))
			if len(fields) >= 2 {
				val, err := strconv.ParseUint(fields[1], 10, 64)
				if err == nil {
					stats.total = val
				}
			}
		} else if bytes.HasPrefix(line, []byte("MemAvailable:")) {
			fields := strings.Fields(string(line))
			if len(fields) >= 2 {
				val, err := strconv.ParseUint(fields[1], 10, 64)
				if err == nil {
					stats.available = val
				}
			}
		}

		// Both values are near top of /proc/meminfo; terminate early once found
		if stats.total > 0 && stats.available > 0 {
			break
		}
	}

	if stats.total == 0 {
		return memStats{}, fmt.Errorf("could not read MemTotal from /proc/meminfo")
	}

	return stats, nil
}

// readFilePrefix reads up to len(buf) bytes from the start of path without
// stat'ing or reading the remainder of the file.
func readFilePrefix(path string, buf []byte) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	n, err := io.ReadFull(f, buf)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return nil, err
	}
	return buf[:n], nil
}

// readMemStatsFromPath reads the prefix of a meminfo file and returns total and available memory in kB
func readMemStatsFromPath(path string) (memStats, error) {
	var buf [procMeminfoReadSize]byte
	data, err := readFilePrefix(path, buf[:])
	if err != nil {
		return memStats{}, err
	}
	return parseMemStats(data)
}

// getMemStats reads the top of /proc/meminfo and returns total and available memory in kB
func getMemStats() (memStats, error) {
	return readMemStatsFromPath(defaultProcMeminfoPath)
}

// GetRAMUsage calculates the RAM usage percentage
func GetRAMUsage() (uint16, error) {
	stats, err := getMemStats()
	if err != nil {
		return 0, err
	}

	if stats.total == 0 {
		return 0, nil
	}

	used := stats.total - stats.available
	usage := (used * 100) / stats.total

	return uint16(usage), nil
}

// parseCPUStats parses CPU idle and total ticks from /proc/stat bytes
func parseCPUStats(data []byte) (cpuStats, error) {
	rem := data
	for len(rem) > 0 {
		var line []byte
		idx := bytes.IndexByte(rem, '\n')
		if idx >= 0 {
			line = rem[:idx]
			rem = rem[idx+1:]
		} else {
			line = rem
			rem = nil
		}

		if bytes.HasPrefix(line, []byte("cpu ")) {
			fields := strings.Fields(string(line))
			if len(fields) < 5 {
				return cpuStats{}, fmt.Errorf("unexpected /proc/stat format")
			}

			var total uint64
			var idle uint64

			for i := 1; i < len(fields); i++ {
				val, err := strconv.ParseUint(fields[i], 10, 64)
				if err != nil {
					return cpuStats{}, err
				}
				total += val
				if i == 4 || i == 5 { // idle and iowait
					idle += val
				}
			}

			return cpuStats{idle: idle, total: total}, nil
		}
	}

	return cpuStats{}, fmt.Errorf("cpu stats not found in /proc/stat")
}

// readCPUStatsFromPath reads the first line of a stat file and returns idle and total time
func readCPUStatsFromPath(path string) (cpuStats, error) {
	var buf [procStatReadSize]byte
	data, err := readFilePrefix(path, buf[:])
	if err != nil {
		return cpuStats{}, err
	}
	if idx := bytes.IndexByte(data, '\n'); idx >= 0 {
		data = data[:idx]
	}
	return parseCPUStats(data)
}

// getCPUStats reads the first line of /proc/stat and returns idle and total time
func getCPUStats() (cpuStats, error) {
	return readCPUStatsFromPath(defaultProcStatPath)
}

// calculateCPUDelta computes the CPU utilization percentage between two samples
func calculateCPUDelta(s1, s2 cpuStats) uint16 {
	if s2.total <= s1.total {
		return 0
	}
	totalDiff := s2.total - s1.total

	var idleDiff uint64
	if s2.idle > s1.idle {
		idleDiff = s2.idle - s1.idle
	}
	if idleDiff > totalDiff {
		idleDiff = totalDiff
	}

	usage := (totalDiff - idleDiff) * 100 / totalDiff
	if usage > 100 {
		usage = 100
	}

	return uint16(usage)
}

// GetCPUUsage calculates the CPU usage percentage over a short interval (standalone/one-shot)
func GetCPUUsage() (uint16, error) {
	s1, err := getCPUStats()
	if err != nil {
		return 0, err
	}

	time.Sleep(100 * time.Millisecond)

	s2, err := getCPUStats()
	if err != nil {
		return 0, err
	}

	return calculateCPUDelta(s1, s2), nil
}

// parseGpuMetrics parses GPU and average NPU utilization from an AMDGPU sysfs
// gpu_metrics binary table (struct gpu_metrics_v3_0 for Strix/Gorgon Point APUs).
func parseGpuMetrics(data []byte) (uint16, uint16, error) {
	if len(data) < gpuMetricsV3MinSize {
		return 0, 0, fmt.Errorf("gpu_metrics data too short: got %d bytes, need at least %d", len(data), gpuMetricsV3MinSize)
	}

	structSize := binary.LittleEndian.Uint16(data[0:2])
	formatRev := data[2]
	contentRev := data[3]

	if formatRev != gpuMetricsV3FormatRevision {
		return 0, 0, fmt.Errorf("unsupported gpu_metrics format revision %d.%d (expected %d.x)", formatRev, contentRev, gpuMetricsV3FormatRevision)
	}
	if int(structSize) < gpuMetricsV3MinSize {
		return 0, 0, fmt.Errorf("gpu_metrics structure_size %d too small (need at least %d)", structSize, gpuMetricsV3MinSize)
	}

	rawGfx := binary.LittleEndian.Uint16(data[gpuMetricsV3GfxActivityOffset : gpuMetricsV3GfxActivityOffset+2])
	var gpuUsage uint16
	if rawGfx != gpuMetricsUnsupportedValue {
		if rawGfx > 100 {
			rawGfx = 100
		}
		gpuUsage = rawGfx
	}

	var sum uint16
	var validCount uint16
	for i := 0; i < gpuMetricsV3IpuActivityCount; i++ {
		offset := gpuMetricsV3IpuActivityOffset + i*2
		val := binary.LittleEndian.Uint16(data[offset : offset+2])
		if val == gpuMetricsUnsupportedValue {
			continue
		}
		if val > 100 {
			val = 100
		}
		sum += val
		validCount++
	}

	var npuUsage uint16
	if validCount > 0 {
		npuUsage = sum / validCount
	}

	return gpuUsage, npuUsage, nil
}

// readAndParseGpuMetricsFromGlob discovers and parses a v3.x gpu_metrics sysfs file,
// honoring GPU_METRICS_PATH if set. Returns the parsed GPU/NPU usage and resolved path.
func readAndParseGpuMetricsFromGlob(globPattern string) (uint16, uint16, string, error) {
	if envPath := os.Getenv("GPU_METRICS_PATH"); envPath != "" {
		data, err := os.ReadFile(envPath)
		if err != nil {
			return 0, 0, "", fmt.Errorf("error reading gpu_metrics (%s): %w", envPath, err)
		}
		gpu, npu, err := parseGpuMetrics(data)
		if err != nil {
			return 0, 0, "", fmt.Errorf("error parsing gpu_metrics (%s): %w", envPath, err)
		}
		return gpu, npu, envPath, nil
	}

	matches, err := filepath.Glob(globPattern)
	if err != nil {
		return 0, 0, "", fmt.Errorf("error searching for gpu_metrics: %w", err)
	}
	if len(matches) == 0 {
		return 0, 0, "", fmt.Errorf("no gpu_metrics files found matching %s", globPattern)
	}

	var lastErr error
	for _, path := range matches {
		data, err := os.ReadFile(path)
		if err != nil {
			lastErr = err
			continue
		}
		gpu, npu, err := parseGpuMetrics(data)
		if err != nil {
			lastErr = fmt.Errorf("%s: %w", path, err)
			continue
		}
		return gpu, npu, path, nil
	}

	return 0, 0, "", fmt.Errorf("no valid v3.x gpu_metrics found: %w", lastErr)
}

// GetGpuAndNpuUsage gets both GPU and NPU utilization from sysfs gpu_metrics
func GetGpuAndNpuUsage() (uint16, uint16, error) {
	gpu, npu, _, err := readAndParseGpuMetricsFromGlob(defaultGpuMetricsGlob)
	return gpu, npu, err
}

// MonitorInterface defines the methods available for monitoring system resources
type MonitorInterface interface {
	GetCPUUsage() (uint16, error)
	GetGpuAndNpuUsage() (uint16, uint16, error)
	GetRAMUsage() (uint16, error)
}

// Monitor handles interacting with system resource monitoring
type Monitor struct {
	mu             sync.Mutex
	lastCPU        cpuStats
	hasLastCPU     bool
	gpuMetricsFn   func() ([]byte, error)
	gpuMetricsGlob string
	gpuMetricsPath string
	cpuStatsFn     func() (cpuStats, error)
	sleepFn        func(time.Duration)
}

// NewMonitor creates a new Monitor instance and captures baseline CPU stats
func NewMonitor() *Monitor {
	m := &Monitor{
		gpuMetricsGlob: defaultGpuMetricsGlob,
		cpuStatsFn:     getCPUStats,
		sleepFn:        time.Sleep,
	}
	if stats, err := m.readCPUStats(); err == nil {
		m.lastCPU = stats
		m.hasLastCPU = true
	}
	return m
}

func (m *Monitor) readCPUStats() (cpuStats, error) {
	if m.cpuStatsFn != nil {
		return m.cpuStatsFn()
	}
	return getCPUStats()
}

func (m *Monitor) sleep(d time.Duration) {
	if m.sleepFn != nil {
		m.sleepFn(d)
		return
	}
	time.Sleep(d)
}

// GetCPUUsage calculates the CPU usage percentage since the previous tick without sleeping
func (m *Monitor) GetCPUUsage() (uint16, error) {
	curr, err := m.readCPUStats()
	if err != nil {
		return 0, err
	}

	m.mu.Lock()
	if m.hasLastCPU && curr.total > m.lastCPU.total {
		usage := calculateCPUDelta(m.lastCPU, curr)
		m.lastCPU = curr
		m.mu.Unlock()
		return usage, nil
	}
	prevHasLast := m.hasLastCPU
	prevLast := m.lastCPU
	m.mu.Unlock()

	m.sleep(100 * time.Millisecond)

	next, err := m.readCPUStats()
	if err != nil {
		m.mu.Lock()
		if (m.hasLastCPU == prevHasLast && m.lastCPU == prevLast) || !m.hasLastCPU || curr.total > m.lastCPU.total {
			m.lastCPU = curr
			m.hasLastCPU = true
		}
		m.mu.Unlock()
		return 0, err
	}

	usage := calculateCPUDelta(curr, next)

	m.mu.Lock()
	if (m.hasLastCPU == prevHasLast && m.lastCPU == prevLast) || !m.hasLastCPU || next.total > m.lastCPU.total {
		m.lastCPU = next
		m.hasLastCPU = true
	}
	m.mu.Unlock()

	return usage, nil
}

// GetGpuAndNpuUsage gets the GPU and NPU utilization from sysfs gpu_metrics
func (m *Monitor) GetGpuAndNpuUsage() (uint16, uint16, error) {
	m.mu.Lock()
	fn := m.gpuMetricsFn
	cachedPath := m.gpuMetricsPath
	glob := m.gpuMetricsGlob
	m.mu.Unlock()

	if fn != nil {
		data, err := fn()
		if err != nil {
			return 0, 0, err
		}
		return parseGpuMetrics(data)
	}

	if glob == "" {
		glob = defaultGpuMetricsGlob
	}

	if os.Getenv("GPU_METRICS_PATH") == "" && cachedPath != "" {
		if data, err := os.ReadFile(cachedPath); err == nil {
			if gpu, npu, err := parseGpuMetrics(data); err == nil {
				return gpu, npu, nil
			}
		}
		m.mu.Lock()
		if m.gpuMetricsPath == cachedPath {
			m.gpuMetricsPath = ""
		}
		m.mu.Unlock()
	}

	gpu, npu, resolvedPath, err := readAndParseGpuMetricsFromGlob(glob)
	if err != nil {
		return 0, 0, err
	}

	if os.Getenv("GPU_METRICS_PATH") == "" {
		m.mu.Lock()
		m.gpuMetricsPath = resolvedPath
		m.mu.Unlock()
	}

	return gpu, npu, nil
}

// GetRAMUsage calculates the RAM usage percentage
func (m *Monitor) GetRAMUsage() (uint16, error) {
	return GetRAMUsage()
}
