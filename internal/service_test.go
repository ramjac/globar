package internal

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"strings"
	"testing"
	"time"
)

// MockLightbar is a mock implementation of LightbarInterface
type MockLightbar struct {
	GetStatusFn     func() (LightbarStatus, error)
	SetBrightnessFn func(brightness uint8) error
	SetRGBFn        func(r, g, b uint8) error
}

func (m *MockLightbar) GetStatus() (LightbarStatus, error) {
	return m.GetStatusFn()
}

func (m *MockLightbar) SetBrightness(brightness uint8) error {
	return m.SetBrightnessFn(brightness)
}

func (m *MockLightbar) SetRGB(r, g, b uint8) error {
	return m.SetRGBFn(r, g, b)
}

// MockMonitor is a mock implementation of MonitorInterface
type MockMonitor struct {
	GetCPUUsageFn       func() (uint16, error)
	GetGpuAndNpuUsageFn func() (uint16, uint16, error)
	GetRAMUsageFn       func() (uint16, error)
}

func (m *MockMonitor) GetCPUUsage() (uint16, error) {
	return m.GetCPUUsageFn()
}

func (m *MockMonitor) GetGpuAndNpuUsage() (uint16, uint16, error) {
	return m.GetGpuAndNpuUsageFn()
}

func (m *MockMonitor) GetRAMUsage() (uint16, error) {
	return m.GetRAMUsageFn()
}

func TestService_UpdateLightbar_Success(t *testing.T) {
	var gotBrightness uint8
	var gotR, gotG, gotB uint8

	mockLightbar := &MockLightbar{
		GetStatusFn: func() (LightbarStatus, error) { return LightbarStatus{}, nil },
		SetBrightnessFn: func(brightness uint8) error {
			gotBrightness = brightness
			return nil
		},
		SetRGBFn: func(r, g, b uint8) error {
			gotR, gotG, gotB = r, g, b
			return nil
		},
	}
	mockMonitor := &MockMonitor{
		GetCPUUsageFn:       func() (uint16, error) { return 20, nil },
		GetGpuAndNpuUsageFn: func() (uint16, uint16, error) { return 40, 50, nil },
		GetRAMUsageFn:       func() (uint16, error) { return 50, nil },
	}

	service := NewService(mockLightbar, mockMonitor, false)
	err := service.updateLightbar()
	if err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}

	// gpu=40 -> red=40, cpu=20 -> green=20, npu=50 -> blue=50 (sum=110 >= 30)
	if gotR != 40 || gotG != 20 || gotB != 50 {
		t.Errorf("Expected RGB (40, 20, 50), got (%d, %d, %d)", gotR, gotG, gotB)
	}
	// avgUsage = (20+40+50)/3 = 36; load = (50+36)/2 = 43; brightness = 20 + (43*80)/100 = 20 + 34 = 54
	if gotBrightness != 54 {
		t.Errorf("Expected brightness 54, got %d", gotBrightness)
	}
}

func TestService_UpdateLightbar_BaselineGlow(t *testing.T) {
	var gotBrightness uint8
	var gotR, gotG, gotB uint8

	mockLightbar := &MockLightbar{
		GetStatusFn: func() (LightbarStatus, error) { return LightbarStatus{}, nil },
		SetBrightnessFn: func(brightness uint8) error {
			gotBrightness = brightness
			return nil
		},
		SetRGBFn: func(r, g, b uint8) error {
			gotR, gotG, gotB = r, g, b
			return nil
		},
	}
	mockMonitor := &MockMonitor{
		GetCPUUsageFn:       func() (uint16, error) { return 0, nil },
		GetGpuAndNpuUsageFn: func() (uint16, uint16, error) { return 0, 0, nil },
		GetRAMUsageFn:       func() (uint16, error) { return 0, nil },
	}

	service := NewService(mockLightbar, mockMonitor, false)
	err := service.updateLightbar()
	if err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}

	// sum = 0 < 30, each channel gets +10
	if gotR != 10 || gotG != 10 || gotB != 10 {
		t.Errorf("Expected baseline glow RGB (10, 10, 10), got (%d, %d, %d)", gotR, gotG, gotB)
	}
	// avgUsage = 0; brightness = 0/2 + 20 = 20
	if gotBrightness != 20 {
		t.Errorf("Expected baseline brightness 20, got %d", gotBrightness)
	}
}

func TestService_UpdateLightbar_Clamping(t *testing.T) {
	var gotBrightness uint8
	var gotR, gotG, gotB uint8

	mockLightbar := &MockLightbar{
		GetStatusFn: func() (LightbarStatus, error) { return LightbarStatus{}, nil },
		SetBrightnessFn: func(brightness uint8) error {
			gotBrightness = brightness
			return nil
		},
		SetRGBFn: func(r, g, b uint8) error {
			gotR, gotG, gotB = r, g, b
			return nil
		},
	}
	mockMonitor := &MockMonitor{
		GetCPUUsageFn:       func() (uint16, error) { return 120, nil },
		GetGpuAndNpuUsageFn: func() (uint16, uint16, error) { return 150, 200, nil },
		GetRAMUsageFn:       func() (uint16, error) { return 110, nil },
	}

	service := NewService(mockLightbar, mockMonitor, false)
	err := service.updateLightbar()
	if err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}

	// Metrics > 100 must be clamped to 100
	if gotR != 100 || gotG != 100 || gotB != 100 {
		t.Errorf("Expected clamped RGB (100, 100, 100), got (%d, %d, %d)", gotR, gotG, gotB)
	}
	if gotBrightness != 100 {
		t.Errorf("Expected clamped brightness 100, got %d", gotBrightness)
	}
}

func TestService_UpdateLightbar_BrightnessScaling(t *testing.T) {
	testCases := []struct {
		name           string
		cpu            uint16
		gpu            uint16
		npu            uint16
		ram            uint16
		wantBrightness uint8
	}{
		{"0% load -> baseline 20", 0, 0, 0, 0, 20},
		{"25% load -> 40", 25, 25, 25, 25, 40},
		{"50% load -> 60", 50, 50, 50, 50, 60},
		{"75% load -> 80", 75, 75, 75, 75, 80},
		{"100% load -> 100", 100, 100, 100, 100, 100},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var gotBrightness uint8
			mockLightbar := &MockLightbar{
				GetStatusFn: func() (LightbarStatus, error) { return LightbarStatus{}, nil },
				SetBrightnessFn: func(brightness uint8) error {
					gotBrightness = brightness
					return nil
				},
				SetRGBFn: func(r, g, b uint8) error { return nil },
			}
			mockMonitor := &MockMonitor{
				GetCPUUsageFn:       func() (uint16, error) { return tc.cpu, nil },
				GetGpuAndNpuUsageFn: func() (uint16, uint16, error) { return tc.gpu, tc.npu, nil },
				GetRAMUsageFn:       func() (uint16, error) { return tc.ram, nil },
			}

			svc := NewService(mockLightbar, mockMonitor, false)
			if err := svc.updateLightbar(); err != nil {
				t.Fatalf("updateLightbar failed: %v", err)
			}
			if gotBrightness != tc.wantBrightness {
				t.Errorf("For %s, expected brightness %d, got %d", tc.name, tc.wantBrightness, gotBrightness)
			}
		})
	}
}

func TestService_UpdateLightbar_MonitorError(t *testing.T) {
	mockLightbar := &MockLightbar{
		GetStatusFn:     func() (LightbarStatus, error) { return LightbarStatus{}, nil },
		SetBrightnessFn: func(brightness uint8) error { return nil },
		SetRGBFn:        func(r, g, b uint8) error { return nil },
	}
	mockMonitor := &MockMonitor{
		GetCPUUsageFn: func() (uint16, error) { return 0, fmt.Errorf("cpu error") },
	}

	service := NewService(mockLightbar, mockMonitor, true)
	err := service.updateLightbar()
	if err == nil {
		t.Error("Expected error from monitor, got nil")
	}
}

func TestService_UpdateLightbar_LightbarError(t *testing.T) {
	mockLightbar := &MockLightbar{
		GetStatusFn:     func() (LightbarStatus, error) { return LightbarStatus{}, nil },
		SetBrightnessFn: func(brightness uint8) error { return nil },
		SetRGBFn:        func(r, g, b uint8) error { return fmt.Errorf("lightbar error") },
	}
	mockMonitor := &MockMonitor{
		GetCPUUsageFn:       func() (uint16, error) { return 20, nil },
		GetGpuAndNpuUsageFn: func() (uint16, uint16, error) { return 40, 60, nil },
		GetRAMUsageFn:       func() (uint16, error) { return 50, nil },
	}

	service := NewService(mockLightbar, mockMonitor, false)
	err := service.updateLightbar()
	if err == nil {
		t.Error("Expected error from lightbar, got nil")
	}
}

func TestService_UpdateLightbar_ConditionalWrites(t *testing.T) {
	rgbWriteCount := 0
	brightnessWriteCount := 0

	mockLightbar := &MockLightbar{
		GetStatusFn: func() (LightbarStatus, error) { return LightbarStatus{}, nil },
		SetBrightnessFn: func(brightness uint8) error {
			brightnessWriteCount++
			return nil
		},
		SetRGBFn: func(r, g, b uint8) error {
			rgbWriteCount++
			return nil
		},
	}

	cpuVal := uint16(20)
	gpuVal := uint16(40)
	npuVal := uint16(50)
	ramVal := uint16(50)

	mockMonitor := &MockMonitor{
		GetCPUUsageFn:       func() (uint16, error) { return cpuVal, nil },
		GetGpuAndNpuUsageFn: func() (uint16, uint16, error) { return gpuVal, npuVal, nil },
		GetRAMUsageFn:       func() (uint16, error) { return ramVal, nil },
	}

	service := NewService(mockLightbar, mockMonitor, false)

	// First update: should write to both
	if err := service.updateLightbar(); err != nil {
		t.Fatalf("First update failed: %v", err)
	}
	if rgbWriteCount != 1 || brightnessWriteCount != 1 {
		t.Fatalf("Expected 1 RGB write and 1 brightness write, got rgb=%d brightness=%d", rgbWriteCount, brightnessWriteCount)
	}

	// Second update with identical metrics: should NOT write to sysfs
	if err := service.updateLightbar(); err != nil {
		t.Fatalf("Second update failed: %v", err)
	}
	if rgbWriteCount != 1 || brightnessWriteCount != 1 {
		t.Errorf("Expected writes to be skipped on unchanged values, got rgb=%d brightness=%d", rgbWriteCount, brightnessWriteCount)
	}

	// Third update: only GPU changes -> should write RGB, but skip brightness if brightness didn't change
	// avgUsage = (20 + 41 + 50)/3 = 37 -> brightness = (50+37)/2 + 20 = 43 + 20 = 63 (unchanged!)
	gpuVal = 41
	if err := service.updateLightbar(); err != nil {
		t.Fatalf("Third update failed: %v", err)
	}
	if rgbWriteCount != 2 {
		t.Errorf("Expected RGB write count 2 after GPU changed, got %d", rgbWriteCount)
	}
	if brightnessWriteCount != 1 {
		t.Errorf("Expected brightness write to be skipped when brightness is unchanged, got %d", brightnessWriteCount)
	}
}

func TestService_UpdateLightbar_GpuTelemetryDegradation(t *testing.T) {
	var gotR, gotG, gotB, gotBrightness uint8

	mockLightbar := &MockLightbar{
		GetStatusFn: func() (LightbarStatus, error) { return LightbarStatus{}, nil },
		SetBrightnessFn: func(brightness uint8) error {
			gotBrightness = brightness
			return nil
		},
		SetRGBFn: func(r, g, b uint8) error {
			gotR, gotG, gotB = r, g, b
			return nil
		},
	}

	gpuErr := fmt.Errorf("sysfs gpu_metrics failed")
	mockMonitor := &MockMonitor{
		GetCPUUsageFn: func() (uint16, error) { return 60, nil },
		GetGpuAndNpuUsageFn: func() (uint16, uint16, error) {
			if gpuErr != nil {
				return 0, 0, gpuErr
			}
			return 50, 40, nil
		},
		GetRAMUsageFn: func() (uint16, error) { return 40, nil },
	}

	origLog := log.Writer()
	var logBuf bytes.Buffer
	log.SetOutput(&logBuf)
	defer log.SetOutput(origLog)

	service := NewService(mockLightbar, mockMonitor, false)
	service.telemetryBackoff = 0 // no backoff; exercise per-tick degradation and recovery

	// Update when GPU/NPU telemetry is failing
	// CPU=60, RAM=40, GPU/NPU fallback to 0
	// sum = 0 + 60 + 0 = 60 >= 30 (no baseline addition) -> R=0, G=60, B=0
	// avgUsage = (60 + 0 + 0)/3 = 20 -> load = (40 + 20)/2 = 30 -> brightness = 20 + (30*80)/100 = 44
	err := service.updateLightbar()
	if err != nil {
		t.Fatalf("Expected updateLightbar to succeed despite telemetry failure, got: %v", err)
	}
	if gotG != 60 || gotR != 0 || gotB != 0 {
		t.Errorf("Expected RGB (0, 60, 0) during telemetry degradation, got (%d, %d, %d)", gotR, gotG, gotB)
	}
	if gotBrightness != 44 {
		t.Errorf("Expected brightness 44 during telemetry degradation, got %d", gotBrightness)
	}
	if strings.Contains(logBuf.String(), "retrying in") {
		t.Errorf("Expected warning log without retry duration when backoff is disabled, got %q", logBuf.String())
	}

	// Now recover telemetry
	gpuErr = nil
	err = service.updateLightbar()
	if err != nil {
		t.Fatalf("Expected updateLightbar to succeed after recovery, got: %v", err)
	}
	if gotR != 50 || gotG != 60 || gotB != 40 {
		t.Errorf("Expected restored RGB (50, 60, 40), got (%d, %d, %d)", gotR, gotG, gotB)
	}
}

func TestService_UpdateLightbar_TelemetryBackoff(t *testing.T) {
	origLog := log.Writer()
	var logBuf bytes.Buffer
	log.SetOutput(&logBuf)
	defer log.SetOutput(origLog)

	mockLightbar := &MockLightbar{
		GetStatusFn:     func() (LightbarStatus, error) { return LightbarStatus{}, nil },
		SetBrightnessFn: func(brightness uint8) error { return nil },
		SetRGBFn:        func(r, g, b uint8) error { return nil },
	}

	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	var gpuCalls int
	var gpuCallDuration time.Duration
	gpuErr := fmt.Errorf("sysfs gpu_metrics failed")
	mockMonitor := &MockMonitor{
		GetCPUUsageFn: func() (uint16, error) { return 60, nil },
		GetGpuAndNpuUsageFn: func() (uint16, uint16, error) {
			gpuCalls++
			now = now.Add(gpuCallDuration)
			if gpuErr != nil {
				return 0, 0, gpuErr
			}
			return 50, 40, nil
		},
		GetRAMUsageFn: func() (uint16, error) { return 40, nil },
	}

	service := NewService(mockLightbar, mockMonitor, false)
	service.nowFn = func() time.Time { return now }

	// Transient failures below threshold (2 < 3) should not arm backoff
	for i := 1; i <= 2; i++ {
		if err := service.updateLightbar(); err != nil {
			t.Fatalf("Expected updateLightbar to succeed on transient failure %d, got: %v", i, err)
		}
		if gpuCalls != i {
			t.Fatalf("Expected %d telemetry calls after transient failure %d, got %d", i, i, gpuCalls)
		}
		if !service.telemetryBackoffUntil.IsZero() {
			t.Fatalf("Expected no backoff after %d transient failures", i)
		}
	}

	// Recovery resets the consecutive failure counter
	gpuErr = nil
	if err := service.updateLightbar(); err != nil {
		t.Fatalf("Expected updateLightbar to succeed on transient recovery, got: %v", err)
	}
	if gpuCalls != 3 {
		t.Fatalf("Expected 3 telemetry calls after transient recovery, got %d", gpuCalls)
	}
	if service.telemetryFailures != 0 {
		t.Errorf("Expected telemetryFailures to reset to 0 after recovery, got %d", service.telemetryFailures)
	}

	// 3 consecutive failures arm the 5-minute backoff, measured from after the call returns
	gpuErr = fmt.Errorf("sysfs gpu_metrics failed")
	gpuCallDuration = 1 * time.Second
	for i := 1; i <= 3; i++ {
		if err := service.updateLightbar(); err != nil {
			t.Fatalf("Expected updateLightbar to succeed on failure %d, got: %v", i, err)
		}
	}
	if gpuCalls != 6 {
		t.Fatalf("Expected 6 telemetry calls after 3 consecutive failures, got %d", gpuCalls)
	}
	wantBackoffUntil := now.Add(defaultTelemetryBackoff)
	if !service.telemetryBackoffUntil.Equal(wantBackoffUntil) {
		t.Errorf("Expected backoff until %v, got %v", wantBackoffUntil, service.telemetryBackoffUntil)
	}

	// Update within the backoff window (even 4m59s later): no new telemetry read is performed
	now = now.Add(defaultTelemetryBackoff - time.Second)
	if err := service.updateLightbar(); err != nil {
		t.Fatalf("Expected updateLightbar to succeed during backoff, got: %v", err)
	}
	if gpuCalls != 6 {
		t.Errorf("Expected telemetry read to be skipped during backoff, got %d calls", gpuCalls)
	}

	// Once the backoff elapses, retry; a failure immediately re-arms the 5-minute window
	now = now.Add(time.Second)
	if err := service.updateLightbar(); err != nil {
		t.Fatalf("Expected updateLightbar to succeed after backoff, got: %v", err)
	}
	if gpuCalls != 7 {
		t.Errorf("Expected a retry after backoff elapsed, got %d calls", gpuCalls)
	}

	// Within the new window: skipped again
	now = now.Add(time.Minute)
	if err := service.updateLightbar(); err != nil {
		t.Fatalf("Expected updateLightbar to succeed during second backoff, got: %v", err)
	}
	if gpuCalls != 7 {
		t.Errorf("Expected telemetry read to be skipped during second backoff, got %d calls", gpuCalls)
	}

	// Telemetry recovers after the next backoff elapses
	gpuErr = nil
	now = now.Add(defaultTelemetryBackoff)
	if err := service.updateLightbar(); err != nil {
		t.Fatalf("Expected updateLightbar to succeed after recovery, got: %v", err)
	}
	if gpuCalls != 8 {
		t.Errorf("Expected telemetry call after recovery, got %d calls", gpuCalls)
	}
	if service.lastTelemetryErr != "" {
		t.Errorf("Expected telemetry error to be cleared after recovery")
	}
	if service.telemetryFailures != 0 {
		t.Errorf("Expected telemetryFailures to be 0 after recovery, got %d", service.telemetryFailures)
	}
	if !service.telemetryBackoffUntil.IsZero() {
		t.Errorf("Expected telemetryBackoffUntil to be zeroed after recovery, got %v", service.telemetryBackoffUntil)
	}
}

func TestService_Run_ContextCancel(t *testing.T) {
	mockLightbar := &MockLightbar{
		GetStatusFn:     func() (LightbarStatus, error) { return LightbarStatus{}, nil },
		SetBrightnessFn: func(brightness uint8) error { return nil },
		SetRGBFn:        func(r, g, b uint8) error { return nil },
	}
	mockMonitor := &MockMonitor{
		GetCPUUsageFn:       func() (uint16, error) { return 10, nil },
		GetGpuAndNpuUsageFn: func() (uint16, uint16, error) { return 10, 10, nil },
		GetRAMUsageFn:       func() (uint16, error) { return 10, nil },
	}

	service := NewService(mockLightbar, mockMonitor, false)

	ctx, cancel := context.WithCancel(context.Background())
	// Cancel immediately to test graceful termination
	cancel()

	done := make(chan struct{})
	go func() {
		service.Run(ctx)
		close(done)
	}()

	select {
	case <-done:
		// Succeeded in stopping gracefully
	case <-time.After(1 * time.Second):
		t.Fatal("Service.Run did not terminate upon context cancellation")
	}
}

func TestService_SetInterval(t *testing.T) {
	service := NewService(&MockLightbar{}, &MockMonitor{}, false)

	// Valid positive interval
	service.SetInterval(250 * time.Millisecond)
	if service.interval != 250*time.Millisecond {
		t.Errorf("Expected interval 250ms, got %v", service.interval)
	}

	// Non-positive interval should be ignored
	service.SetInterval(-1 * time.Second)
	if service.interval != 250*time.Millisecond {
		t.Errorf("Expected interval to remain 250ms when negative interval is passed, got %v", service.interval)
	}
}

func TestService_UpdateLightbar_VerboseLogsOnlyOnChange(t *testing.T) {
	// Capture the standard logger output; restore it afterwards.
	orig := log.Writer()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(orig)

	cpu, gpu, npu, ram := uint16(10), uint16(20), uint16(30), uint16(40)
	mockMonitor := &MockMonitor{
		GetCPUUsageFn:       func() (uint16, error) { return cpu, nil },
		GetGpuAndNpuUsageFn: func() (uint16, uint16, error) { return gpu, npu, nil },
		GetRAMUsageFn:       func() (uint16, error) { return ram, nil },
	}
	mockLightbar := &MockLightbar{
		GetStatusFn:     func() (LightbarStatus, error) { return LightbarStatus{}, nil },
		SetBrightnessFn: func(brightness uint8) error { return nil },
		SetRGBFn:        func(r, g, b uint8) error { return nil },
	}

	svc := NewService(mockLightbar, mockMonitor, true)

	// First tick writes to the lightbar, so a verbose log line is expected.
	if err := svc.updateLightbar(); err != nil {
		t.Fatalf("updateLightbar failed: %v", err)
	}
	if got := strings.Count(buf.String(), "\n"); got != 1 {
		t.Fatalf("Expected 1 log line after initial update, got %d", got)
	}
	if !strings.Contains(buf.String(), "Updated Lightbar") {
		t.Errorf("Expected log line to contain \"Updated Lightbar\", got %q", buf.String())
	}

	// No value change: no write to the lightbar, so no new log line.
	if err := svc.updateLightbar(); err != nil {
		t.Fatalf("updateLightbar failed: %v", err)
	}
	if got := strings.Count(buf.String(), "\n"); got != 1 {
		t.Errorf("Expected still 1 log line after unchanged update, got %d", got)
	}

	// CPU change alters green and brightness: a new log line is expected.
	cpu = 60
	if err := svc.updateLightbar(); err != nil {
		t.Fatalf("updateLightbar failed: %v", err)
	}
	if got := strings.Count(buf.String(), "\n"); got != 2 {
		t.Errorf("Expected 2 log lines after CPU change, got %d", got)
	}
}
