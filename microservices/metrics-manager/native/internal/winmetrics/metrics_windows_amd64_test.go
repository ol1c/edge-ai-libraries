package winmetrics

import (
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestMemoryBandwidth(t *testing.T) {
	var state membwState
	var points batch
	start := time.Now()
	state.sample(&points, start, 1<<40, 100)
	state.sample(&points, start, 1<<40, 100)
	state.sample(&points, start.Add(2*time.Second), 1<<40+10, 104)
	if len(points) != 1 {
		t.Fatal(points)
	}
	data, err := points[0].Append(nil)
	if err != nil || string(data) != "memory_bandwidth read_bytes_per_second=160,write_bytes_per_second=64,total_bytes_per_second=224\n" {
		t.Fatal(string(data), err)
	}
	points = nil
	state.sample(&points, start.Add(3*time.Second), 0, 105)
	state.sample(&points, start.Add(4*time.Second), 0, 0)
	if len(points) != 0 {
		t.Fatal("counter reset emitted a rate")
	}
	state.sample(&points, start.Add(5*time.Second), 0, 0)
	if len(points) != 1 {
		t.Fatal("missing idle sample")
	}
}

func TestRAPLSamples(t *testing.T) {
	var state raplState
	var points batch
	rows := []energyMeter{{"RAPL_Package0_DRAM", 10, 100}, {"RAPL_Package0_PP1", 10, 100}, {"_Total", 10, 100}}
	state.sample(&points, rows, true)
	if len(points) != 0 {
		t.Fatal("unexpected initial power")
	}
	for index := range rows {
		rows[index].Time += 360
	}
	rows[0].Energy += 100000000
	state.sample(&points, rows, true)
	want := []string{"domain=dram power_w=1.0000", "current_dram_power_consumption_watts=1.0000", "domain=pp1 power_w=0.0000", "type=gpu_cur_power power_w=0.0000"}
	if len(points) != len(want) {
		t.Fatal(points)
	}
	for index, point := range points {
		data, err := point.Append(nil)
		if err != nil || !strings.Contains(string(data), want[index]) {
			t.Fatal(string(data), err)
		}
	}
	points = nil
	rows[0].Energy = 0
	rows[0].Time++
	rows[1].Time++
	state.sample(&points, rows, false)
	if len(points) != 1 || points[0].Tags[0].Value != "pp1" {
		t.Fatal(points)
	}
	points = nil
	state.sample(&points, nil, false)
	rows[1].Time++
	state.sample(&points, rows, false)
	if len(points) != 0 {
		t.Fatal("missing samples must invalidate the baseline")
	}
}

func TestAdapterMemory(t *testing.T) {
	collector := Collector{
		gpu: &gpuState{adapter: &adapter{prefix: "GPU"}, shared: 1024},
		npu: &npuState{adapter: &adapter{prefix: "NPU"}},
	}
	var points batch
	collector.collectMemory(&points, []memoryRow{{"other", 100, 200}, {"gpu", 10, 20}, {"npu", 30, 40}})
	want := []string{"gpu_memory,gpu_id=0,driver=WDDM smem_total_bytes=1024i\n", "gpu_memory,gpu_id=0,driver=WDDM smem_used_bytes=10i\n", "npu memory_bytes=70i\n"}
	if len(points) != len(want) {
		t.Fatalf("got %d memory points, want %d", len(points), len(want))
	}
	for index, point := range points {
		if data, err := point.Append(nil); err != nil || string(data) != want[index] {
			t.Fatalf("memory point %d: %q, %v", index, data, err)
		}
	}
}

func TestGPUThrottle(t *testing.T) {
	for flags, expected := range map[uint32]string{0: "status=0i", 9: "status=1i,average_power=1i,burst_power=0i,current_limit=0i,thermal_limit=1i", 512: "power=1i"} {
		point := throttlePoint(flags)
		data, err := point.Append(nil)
		if err != nil || !strings.Contains(string(data), expected) {
			t.Fatal(string(data), err)
		}
	}
}

func TestClientEngines(t *testing.T) {
	gpu := gpuState{adapter: &adapter{prefix: "GPU"}, nodes: make(map[uint32]string)}
	processes := map[uint32]process{7: {Name: "task", ElapsedTime: 10}}
	rows := []engineRow{{"pid_7_GPU_eng_1_engtype_Copy", 0, 100}, {"pid_7_GPU_eng_2_engtype_Copy", 0, 100}}
	var points batch
	gpu.sampleEngines(&points, processes, rows)
	rows[0].RunningTime, rows[1].RunningTime = 30, 80
	rows[0].Timestamp_Sys100NS, rows[1].Timestamp_Sys100NS = 200, 200
	fields := gpu.sampleEngines(&points, processes, rows)
	points.add("gpu_client", nil, fields[7]...)
	if len(points) != 3 {
		t.Fatal(points)
	}
	for index, expected := range []string{"engine=Copy-1 usage_percent=30.000", "engine=Copy-2 usage_percent=80.000", "engine_busiest=80.000"} {
		data, err := points[index].Append(nil)
		if err != nil || !strings.Contains(string(data), expected) {
			t.Fatal(string(data), err)
		}
	}
}

func TestProcessOwner(t *testing.T) {
	tags := ownerTags(uint32(os.Getpid()))
	if len(tags) != 2 || tags[0].Key != "uid" || !strings.HasPrefix(tags[0].Value, "S-1-") || tags[1].Key != "user" || tags[1].Value == "" {
		t.Fatal("expected SID and user for current process")
	}
}

func TestProcessSamples(t *testing.T) {
	var state processState
	var points batch
	rows := []process{{Name: "task#1", IDProcess: 12, ElapsedTime: 123, Timestamp_Sys100NS: 1000}}
	state.sample(&points, rows)
	rows[0].ElapsedTime++
	rows[0].Timestamp_Sys100NS += 100
	state.sample(&points, rows)
	if len(points) != 0 {
		t.Fatal("first sample or reused PID")
	}
	rows[0].Timestamp_Sys100NS += 100
	rows[0].PercentProcessorTime += 200
	state.sample(&points, rows)
	if len(points) != 1 || points[0].Tags[1].Value != "task" {
		t.Fatal(points)
	}
	data, _ := points[0].Append(nil)
	if state.cpu[12] != 200 || !strings.Contains(string(data), "cpu_percent=200.000") {
		t.Fatal(string(data))
	}
}

func TestLocalHost(t *testing.T) {
	state := Collector{cpu: cpuState{classes: coreClasses()}}
	var points batch
	state.cpu.collect(&points)
	state.acpi.collect(&points)
	state.proc.collect(&points)
	t.Log("process count", len(state.proc.processes))
	for _, point := range points {
		data, err := point.Append(nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Log(string(data))
	}
}

func TestPowerState(t *testing.T) {
	for _, input := range [][]byte{nil, {8, 0, 0, 0, 0, 0, 0, 0}, {7, 0, 0, 0, 2, 0, 0, 0}, {8, 0, 0, 0, 5, 0, 0, 0}} {
		if _, ok := powerState(input); ok {
			t.Fatal(input)
		}
	}
	for raw := byte(1); raw <= 4; raw++ {
		if state, ok := powerState([]byte{8, 0, 0, 0, raw, 0, 0, 0}); !ok || state != int64(raw-1) {
			t.Fatal(raw)
		}
	}
}

func TestLocalAdapters(t *testing.T) {
	gpu := openAdapter("{4d36e968-e325-11ce-bfc1-08002be10318}", "B0A0")
	defer gpu.close()
	npu := openNPU()
	if npu != nil {
		defer npu.close()
	}
	if gpu == nil || npu == nil {
		t.Skipf("GPU %v NPU %v", gpu != nil, npu != nil)
	}
	if gpu.prefix == npu.prefix {
		t.Fatal("identical adapters")
	}
	var points batch
	npu.collect(&points, false)
	npu.collect(&points, false)
	for _, point := range points {
		data, err := point.Append(nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Log(string(data))
	}
}

func TestLocalPMT(t *testing.T) {
	sensor := openPMT()
	if sensor == nil {
		t.Skip("PTL PMT unavailable")
	}
	defer windows.CloseHandle(sensor.file)
	var points batch
	sensor.collect(&points, true, true)
	points = nil
	sensor.collect(&points, true, true)
	for _, point := range points {
		data, err := point.Append(nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Log(string(data))
	}
}

func TestActivity(t *testing.T) {
	for _, test := range []struct {
		sample activity
		want   float64
		valid  bool
	}{
		{activity{30, 200}, 20, true}, {activity{10, 200}, 0, true},
		{activity{10, 100}, 0, false}, {activity{5, 200}, 0, false}, {activity{111, 200}, 0, false},
	} {
		if value, ok := test.sample.percent(activity{10, 100}); value != test.want || ok != test.valid {
			t.Errorf("%v: %v %v", test.sample, value, ok)
		}
	}
}

func TestLocalSysman(t *testing.T) {
	device := openSysman(pciAddress{0, 2, 0})
	if device == nil {
		t.Skip("no local Sysman GPU at 00:02.0")
	}
	for _, point := range device.points() {
		if point.Measurement == "gpu_sysman" {
			t.Fatal("first sample has no delta")
		}
	}
	for _, point := range device.points() {
		data, err := point.Append(nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Log(string(data))
	}
}
