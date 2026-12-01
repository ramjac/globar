package internal

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func buildGpuMetricsV3(structSize uint16, formatRev, contentRev uint8, gfx uint16, ipu [8]uint16) []byte {
	bufLen := int(structSize)
	if bufLen < gpuMetricsV3MinSize {
		bufLen = gpuMetricsV3MinSize
	}
	buf := make([]byte, bufLen)
	binary.LittleEndian.PutUint16(buf[0:2], structSize)
	buf[2] = formatRev
	buf[3] = contentRev
	binary.LittleEndian.PutUint16(buf[gpuMetricsV3GfxActivityOffset:gpuMetricsV3GfxActivityOffset+2], gfx)
	for i, v := range ipu {
		offset := gpuMetricsV3IpuActivityOffset + i*2
		binary.LittleEndian.PutUint16(buf[offset:offset+2], v)
	}
	return buf
}

func TestGetRAMUsage(t *testing.T) {
	// This test might fail in environments without /proc/meminfo
	usage, err := GetRAMUsage()
	if err != nil {
		t.Skipf("Skipping test: %v", err)
	}

	if usage > 100 {
		t.Errorf("Expected usage <= 100, got %d", usage)
	}
}

func TestGetCPUUsage(t *testing.T) {
	// This test might fail in environments without /proc/stat
	usage, err := GetCPUUsage()
	if err != nil {
		t.Skipf("Skipping test: %v", err)
	}

	if usage > 100 {
		t.Errorf("Expected usage <= 100, got %d", usage)
	}
}

func TestParseGpuMetrics(t *testing.T) {
	tests := []struct {
		name    string
		data    []byte
		wantGpu uint16
		wantNpu uint16
		wantErr bool
	}{
		{
			name:    "valid v3.0 data",
			data:    buildGpuMetricsV3(120, 3, 0, 50, [8]uint16{30, 40, 30, 40, 30, 40, 30, 40}),
			wantGpu: 50,
			wantNpu: 35,
		},
		{
			name:    "partial 0xFFFF sentinel columns in ipu",
			data:    buildGpuMetricsV3(120, 3, 0, 42, [8]uint16{30, 40, 0xFFFF, 0xFFFF, 0xFFFF, 0xFFFF, 0xFFFF, 0xFFFF}),
			wantGpu: 42,
			wantNpu: 35,
		},
		{
			name:    "all 0xFFFF in gfx and ipu",
			data:    buildGpuMetricsV3(120, 3, 0, 0xFFFF, [8]uint16{0xFFFF, 0xFFFF, 0xFFFF, 0xFFFF, 0xFFFF, 0xFFFF, 0xFFFF, 0xFFFF}),
			wantGpu: 0,
			wantNpu: 0,
		},
		{
			name:    "values > 100 clamped to 100",
			data:    buildGpuMetricsV3(120, 3, 0, 150, [8]uint16{120, 200, 100, 100, 100, 100, 100, 100}),
			wantGpu: 100,
			wantNpu: 100,
		},
		{
			name:    "unsupported format revision",
			data:    buildGpuMetricsV3(120, 1, 3, 50, [8]uint16{}),
			wantErr: true,
		},
		{
			name:    "data buffer shorter than 62 bytes",
			data:    make([]byte, 61),
			wantErr: true,
		},
		{
			name:    "header structure_size smaller than 62",
			data:    buildGpuMetricsV3(60, 3, 0, 50, [8]uint16{}),
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gpu, npu, err := parseGpuMetrics(tt.data)
			if (err != nil) != tt.wantErr {
				t.Fatalf("parseGpuMetrics() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if gpu != tt.wantGpu || npu != tt.wantNpu {
				t.Errorf("parseGpuMetrics() = (%d, %d), want (%d, %d)", gpu, npu, tt.wantGpu, tt.wantNpu)
			}
		})
	}
}

func TestParseMemStats(t *testing.T) {
	sampleMeminfo := []byte(`MemTotal:       16000000 kB
MemFree:         4000000 kB
MemAvailable:    8000000 kB
Buffers:          500000 kB
Cached:          3500000 kB
`)

	stats, err := parseMemStats(sampleMeminfo)
	if err != nil {
		t.Fatalf("parseMemStats failed: %v", err)
	}

	if stats.total != 16000000 {
		t.Errorf("Expected total 16000000, got %d", stats.total)
	}
	if stats.available != 8000000 {
		t.Errorf("Expected available 8000000, got %d", stats.available)
	}

	// Test missing MemTotal
	_, err = parseMemStats([]byte("MemFree: 1000 kB\n"))
	if err == nil {
		t.Error("Expected error for missing MemTotal, got nil")
	}
}

func TestParseCPUStats(t *testing.T) {
	// cpu user nice system idle iowait irq softirq steal guest guest_nice
	sampleStat := []byte(`cpu  100 20 80 800 0 0 0 0 0 0
cpu0 50 10 40 400 0 0 0 0 0 0
intr 123456
`)

	stats, err := parseCPUStats(sampleStat)
	if err != nil {
		t.Fatalf("parseCPUStats failed: %v", err)
	}

	// total = 100 + 20 + 80 + 800 = 1000
	// idle = 800 (field 4) + 0 (field 5) = 800
	if stats.total != 1000 {
		t.Errorf("Expected total 1000, got %d", stats.total)
	}
	if stats.idle != 800 {
		t.Errorf("Expected idle 800, got %d", stats.idle)
	}

	// Test missing cpu line
	_, err = parseCPUStats([]byte("cpu0 50 10 40 400 0 0 0 0 0 0\n"))
	if err == nil {
		t.Error("Expected error for missing aggregate cpu line, got nil")
	}

	// Test malformed line
	_, err = parseCPUStats([]byte("cpu 1 2\n"))
	if err == nil {
		t.Error("Expected error for malformed cpu line, got nil")
	}
}

func TestCalculateCPUDelta(t *testing.T) {
	s1 := cpuStats{idle: 800, total: 1000}
	s2 := cpuStats{idle: 850, total: 1100}

	// totalDiff = 100, idleDiff = 50 -> usage = (100 - 50) * 100 / 100 = 50%
	usage := calculateCPUDelta(s1, s2)
	if usage != 50 {
		t.Errorf("Expected usage 50%%, got %d%%", usage)
	}

	// totalDiff = 0
	if usageZero := calculateCPUDelta(s1, s1); usageZero != 0 {
		t.Errorf("Expected 0%% for identical stats, got %d%%", usageZero)
	}

	// Counter reset (s2.total < s1.total) must not underflow
	if usageReset := calculateCPUDelta(s2, s1); usageReset != 0 {
		t.Errorf("Expected 0%% when total decreased, got %d%%", usageReset)
	}

	// Idle decreased while total increased must not underflow
	s3 := cpuStats{idle: 700, total: 1100}
	if usageIdleDrop := calculateCPUDelta(s1, s3); usageIdleDrop != 100 {
		t.Errorf("Expected 100%% when idle decreased, got %d%%", usageIdleDrop)
	}
}

func TestMonitor_Methods(t *testing.T) {
	m := NewMonitor()
	if !m.hasLastCPU {
		t.Log("Note: /proc/stat may not be available in this environment")
	}

	// Test Monitor.GetCPUUsage
	usage, err := m.GetCPUUsage()
	if err == nil {
		if usage > 100 {
			t.Errorf("Expected CPU usage <= 100, got %d", usage)
		}
	}

	// Test Monitor.GetRAMUsage
	ramUsage, err := m.GetRAMUsage()
	if err == nil {
		if ramUsage > 100 {
			t.Errorf("Expected RAM usage <= 100, got %d", ramUsage)
		}
	}
}

func TestMonitor_GetGpuAndNpuUsage_SysfsDiscoveryAndCaching(t *testing.T) {
	t.Setenv("GPU_METRICS_PATH", "")
	tmpDir := t.TempDir()

	card0Dir := filepath.Join(tmpDir, "card0", "device")
	card1Dir := filepath.Join(tmpDir, "card1", "device")
	if err := os.MkdirAll(card0Dir, 0755); err != nil {
		t.Fatalf("MkdirAll card0 failed: %v", err)
	}
	if err := os.MkdirAll(card1Dir, 0755); err != nil {
		t.Fatalf("MkdirAll card1 failed: %v", err)
	}

	card0Path := filepath.Join(card0Dir, "gpu_metrics")
	card1Path := filepath.Join(card1Dir, "gpu_metrics")

	// card0 exposes v1.3 discrete GPU metrics -> should be skipped
	if err := os.WriteFile(card0Path, buildGpuMetricsV3(120, 1, 3, 99, [8]uint16{}), 0644); err != nil {
		t.Fatalf("WriteFile card0 failed: %v", err)
	}
	// card1 exposes valid v3.0 APU metrics
	if err := os.WriteFile(card1Path, buildGpuMetricsV3(120, 3, 0, 45, [8]uint16{20, 40, 0xFFFF, 0xFFFF, 0xFFFF, 0xFFFF, 0xFFFF, 0xFFFF}), 0644); err != nil {
		t.Fatalf("WriteFile card1 failed: %v", err)
	}

	m := NewMonitor()
	m.gpuMetricsGlob = filepath.Join(tmpDir, "card*", "device", "gpu_metrics")

	gpu, npu, err := m.GetGpuAndNpuUsage()
	if err != nil {
		t.Fatalf("GetGpuAndNpuUsage() failed: %v", err)
	}
	if gpu != 45 || npu != 30 {
		t.Errorf("got (%d, %d), want (45, 30)", gpu, npu)
	}
	if m.gpuMetricsPath != card1Path {
		t.Errorf("expected cached gpuMetricsPath %q, got %q", card1Path, m.gpuMetricsPath)
	}

	// Update card1 and verify cached path returns the updated values
	if err := os.WriteFile(card1Path, buildGpuMetricsV3(120, 3, 0, 80, [8]uint16{60, 60, 60, 60, 60, 60, 60, 60}), 0644); err != nil {
		t.Fatalf("WriteFile card1 update failed: %v", err)
	}
	gpu, npu, err = m.GetGpuAndNpuUsage()
	if err != nil {
		t.Fatalf("GetGpuAndNpuUsage() cached read failed: %v", err)
	}
	if gpu != 80 || npu != 60 {
		t.Errorf("cached read got (%d, %d), want (80, 60)", gpu, npu)
	}

	// Remove card1 and verify error + cached path cleared
	if err := os.Remove(card1Path); err != nil {
		t.Fatalf("Remove card1 failed: %v", err)
	}
	if _, _, err := m.GetGpuAndNpuUsage(); err == nil {
		t.Fatal("expected error after removing card1 gpu_metrics, got nil")
	}
	if m.gpuMetricsPath != "" {
		t.Errorf("expected gpuMetricsPath to be cleared after failure, got %q", m.gpuMetricsPath)
	}
}

func TestGetGpuAndNpuUsage_EnvOverride(t *testing.T) {
	tmpDir := t.TempDir()
	customPath := filepath.Join(tmpDir, "gpu_metrics")
	if err := os.WriteFile(customPath, buildGpuMetricsV3(120, 3, 0, 77, [8]uint16{10, 30, 50, 70, 0xFFFF, 0xFFFF, 0xFFFF, 0xFFFF}), 0644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	t.Setenv("GPU_METRICS_PATH", customPath)

	gpu, npu, err := GetGpuAndNpuUsage()
	if err != nil {
		t.Fatalf("standalone GetGpuAndNpuUsage() failed: %v", err)
	}
	if gpu != 77 || npu != 40 {
		t.Errorf("standalone GetGpuAndNpuUsage() = (%d, %d), want (77, 40)", gpu, npu)
	}

	m := NewMonitor()
	gpu, npu, err = m.GetGpuAndNpuUsage()
	if err != nil {
		t.Fatalf("Monitor.GetGpuAndNpuUsage() failed: %v", err)
	}
	if gpu != 77 || npu != 40 {
		t.Errorf("Monitor.GetGpuAndNpuUsage() = (%d, %d), want (77, 40)", gpu, npu)
	}
}

func TestMonitor_GetCPUUsage_FallbackDoesNotHoldLock(t *testing.T) {
	tests := []struct {
		name       string
		hasLastCPU bool
		lastCPU    cpuStats
		samples    []cpuStats
		wantFirst  uint16
		wantSecond uint16
	}{
		{
			name:       "no baseline yet",
			hasLastCPU: false,
			samples: []cpuStats{
				{idle: 800, total: 1000}, // fallback curr
				{idle: 850, total: 1100}, // fallback next -> 50%
				{idle: 880, total: 1200}, // fast-path next -> 70%
			},
			wantFirst:  50,
			wantSecond: 70,
		},
		{
			name:       "counter reset",
			hasLastCPU: true,
			lastCPU:    cpuStats{idle: 80000, total: 100000},
			samples: []cpuStats{
				{idle: 100, total: 200}, // reset curr (< lastCPU.total)
				{idle: 160, total: 300}, // fallback next -> 40%
				{idle: 180, total: 400}, // fast-path next -> 80%
			},
			wantFirst:  40,
			wantSecond: 80,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var idx atomic.Int32
			var sleepCalls atomic.Int32

			var m *Monitor
			m = &Monitor{
				hasLastCPU: tt.hasLastCPU,
				lastCPU:    tt.lastCPU,
				gpuMetricsFn: func() ([]byte, error) {
					return buildGpuMetricsV3(62, 3, 0, 25, [8]uint16{}), nil
				},
				cpuStatsFn: func() (cpuStats, error) {
					i := int(idx.Add(1)) - 1
					if i >= len(tt.samples) {
						return cpuStats{}, fmt.Errorf("unexpected extra cpuStatsFn call %d", i)
					}
					return tt.samples[i], nil
				},
				sleepFn: func(d time.Duration) {
					sleepCalls.Add(1)
					if d != 100*time.Millisecond {
						t.Errorf("expected 100ms fallback sleep, got %v", d)
					}
					if !m.mu.TryLock() {
						t.Error("Monitor mutex was held during fallback sleep")
					} else {
						m.mu.Unlock()
					}
					gpu, _, err := m.GetGpuAndNpuUsage()
					if err != nil {
						t.Errorf("GetGpuAndNpuUsage failed during fallback sleep: %v", err)
					}
					if gpu != 25 {
						t.Errorf("expected gpu=25 during fallback sleep, got %d", gpu)
					}
				},
			}

			gotFirst, err := m.GetCPUUsage()
			if err != nil {
				t.Fatalf("first GetCPUUsage() error = %v", err)
			}
			if gotFirst != tt.wantFirst {
				t.Errorf("first GetCPUUsage() = %d, want %d", gotFirst, tt.wantFirst)
			}
			if sleepCalls.Load() != 1 {
				t.Errorf("expected 1 sleep call on fallback, got %d", sleepCalls.Load())
			}

			// Subsequent tick should take the fast path without sleeping again
			gotSecond, err := m.GetCPUUsage()
			if err != nil {
				t.Fatalf("second GetCPUUsage() error = %v", err)
			}
			if gotSecond != tt.wantSecond {
				t.Errorf("second GetCPUUsage() = %d, want %d", gotSecond, tt.wantSecond)
			}
			if sleepCalls.Load() != 1 {
				t.Errorf("expected no additional sleep on fast path, got %d total", sleepCalls.Load())
			}
		})
	}
}

func TestMonitor_GetCPUUsage_FallbackSecondReadError(t *testing.T) {
	var calls atomic.Int32
	m := &Monitor{
		hasLastCPU: true,
		lastCPU:    cpuStats{idle: 9000, total: 10000},
		cpuStatsFn: func() (cpuStats, error) {
			if calls.Add(1) == 1 {
				return cpuStats{idle: 50, total: 100}, nil
			}
			return cpuStats{}, fmt.Errorf("proc stat read failed")
		},
		sleepFn: func(time.Duration) {},
	}

	_, err := m.GetCPUUsage()
	if err == nil {
		t.Fatal("expected error when second CPU stats read fails, got nil")
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.hasLastCPU || m.lastCPU != (cpuStats{idle: 50, total: 100}) {
		t.Errorf("expected lastCPU to be updated to curr {50 100}, got hasLastCPU=%v lastCPU=%+v", m.hasLastCPU, m.lastCPU)
	}
}

func TestMonitor_GetCPUUsage_ConcurrentFallbackDoesNotRegress(t *testing.T) {
	// Goroutine A enters fallback and sleeps until goroutine B has already
	// completed with a newer total (300). When A finishes with total 200,
	// it must not regress m.lastCPU backwards from 300 to 200.
	aSleeping := make(chan struct{})
	bDone := make(chan struct{})

	var readCount atomic.Int32
	var sleepCount atomic.Int32

	m := &Monitor{
		hasLastCPU: false,
		cpuStatsFn: func() (cpuStats, error) {
			switch readCount.Add(1) {
			case 1: // A curr
				return cpuStats{idle: 50, total: 100}, nil
			case 2: // B curr
				return cpuStats{idle: 100, total: 150}, nil
			case 3: // B next (finishes first with higher total)
				return cpuStats{idle: 175, total: 300}, nil
			case 4: // A next (finishes second with lower total)
				return cpuStats{idle: 120, total: 200}, nil
			default:
				return cpuStats{}, fmt.Errorf("unexpected read")
			}
		},
		sleepFn: func(time.Duration) {
			if sleepCount.Add(1) == 1 {
				// Goroutine A
				close(aSleeping)
				<-bDone
			}
		},
	}

	var wg sync.WaitGroup
	wg.Add(2)

	var errA, errB error
	go func() {
		defer wg.Done()
		_, errA = m.GetCPUUsage()
	}()

	<-aSleeping
	go func() {
		defer wg.Done()
		defer close(bDone)
		_, errB = m.GetCPUUsage()
	}()

	wg.Wait()

	if errA != nil || errB != nil {
		t.Fatalf("unexpected errors: errA=%v errB=%v", errA, errB)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lastCPU.total != 300 {
		t.Errorf("expected lastCPU.total to remain 300, got %d", m.lastCPU.total)
	}
}

func TestReadCPUStatsFromPath(t *testing.T) {
	tmpDir := t.TempDir()

	// Realistic multi-KB /proc/stat fixture larger than procStatReadSize (256 bytes)
	var b strings.Builder
	b.WriteString("cpu  100 20 80 800 50 0 0 0 0 0\n")
	for i := 0; i < 32; i++ {
		fmt.Fprintf(&b, "cpu%d 10 2 8 80 5 0 0 0 0 0\n", i)
	}
	b.WriteString("intr " + strings.Repeat("0 ", 200) + "\n")

	if b.Len() <= procStatReadSize {
		t.Fatalf("expected test fixture larger than %d bytes, got %d", procStatReadSize, b.Len())
	}

	validPath := filepath.Join(tmpDir, "stat")
	if err := os.WriteFile(validPath, []byte(b.String()), 0644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	stats, err := readCPUStatsFromPath(validPath)
	if err != nil {
		t.Fatalf("readCPUStatsFromPath() failed: %v", err)
	}
	if stats.total != 1050 || stats.idle != 850 {
		t.Errorf("readCPUStatsFromPath() = %+v, want {idle:850 total:1050}", stats)
	}

	// Only the first line should be inspected; a "cpu " line on line 2 must fail
	secondLinePath := filepath.Join(tmpDir, "stat_second_line")
	secondLineData := "cpu0 50 10 40 400 0 0 0 0 0 0\ncpu  100 20 80 800 0 0 0 0 0 0\n"
	if err := os.WriteFile(secondLinePath, []byte(secondLineData), 0644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	if _, err := readCPUStatsFromPath(secondLinePath); err == nil {
		t.Error("expected error when cpu aggregate line is not on the first line, got nil")
	}

	// Empty file must fail
	emptyPath := filepath.Join(tmpDir, "stat_empty")
	if err := os.WriteFile(emptyPath, nil, 0644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	if _, err := readCPUStatsFromPath(emptyPath); err == nil {
		t.Error("expected error for empty stat file, got nil")
	}

	// Non-existent path must fail
	if _, err := readCPUStatsFromPath(filepath.Join(tmpDir, "missing")); err == nil {
		t.Error("expected error for missing stat file, got nil")
	}
}

func TestReadMemStatsFromPath(t *testing.T) {
	tmpDir := t.TempDir()

	// Realistic /proc/meminfo fixture larger than procMeminfoReadSize (512 bytes)
	var b strings.Builder
	b.WriteString("MemTotal:       32782112 kB\n")
	b.WriteString("MemFree:        12761556 kB\n")
	b.WriteString("MemAvailable:   25259788 kB\n")
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&b, "ExtraField%02d:     123456 kB\n", i)
	}

	if b.Len() <= procMeminfoReadSize {
		t.Fatalf("expected test fixture larger than %d bytes, got %d", procMeminfoReadSize, b.Len())
	}

	validPath := filepath.Join(tmpDir, "meminfo")
	if err := os.WriteFile(validPath, []byte(b.String()), 0644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	stats, err := readMemStatsFromPath(validPath)
	if err != nil {
		t.Fatalf("readMemStatsFromPath() failed: %v", err)
	}
	if stats.total != 32782112 || stats.available != 25259788 {
		t.Errorf("readMemStatsFromPath() = %+v, want {total:32782112 available:25259788}", stats)
	}

	// Missing MemTotal must fail
	missingTotalPath := filepath.Join(tmpDir, "meminfo_no_total")
	if err := os.WriteFile(missingTotalPath, []byte("MemFree: 1000 kB\nMemAvailable: 500 kB\n"), 0644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	if _, err := readMemStatsFromPath(missingTotalPath); err == nil {
		t.Error("expected error when MemTotal is missing, got nil")
	}

	// Non-existent path must fail
	if _, err := readMemStatsFromPath(filepath.Join(tmpDir, "missing")); err == nil {
		t.Error("expected error for missing meminfo file, got nil")
	}
}
