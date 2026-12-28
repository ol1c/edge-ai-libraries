package winmetrics

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/open-edge-platform/edge-ai-libraries/microservices/metrics-manager/native/internal/lineproto"
	"golang.org/x/sys/windows"
)

func TestProcessorMaxMHz(t *testing.T) {
	record := make([]byte, 24)
	record[0], record[1], record[20], record[21] = 4, 22, 0x5c, 0x12
	data := append(record, 127, 4, 0, 0, 0, 0)
	if processorMaxMHz(data) != 4700 || processorMaxMHz(data[:21]) != 0 || processorMaxMHz(append(record, data...)) != 0 {
		t.Fatal("unexpected SMBIOS frequency")
	}
}

func TestCPUActiveSamples(t *testing.T) {
	state := cpuState{xtal: 38400000}
	start := time.Now()
	var points batch
	state.sampleC0(&points, [16]uint64{100, 200}, start)
	state.sampleC0(&points, [16]uint64{19200100, 1, 76800001}, start.Add(2*time.Second))
	if len(points) != 14 {
		t.Fatal(points)
	}
	data, err := points[0].Append(nil)
	if err != nil || !strings.Contains(string(data), "cpu_c0_state_residency_percent=25.000") {
		t.Fatal(string(data), err)
	}
}

func TestCPUIdleSamples(t *testing.T) {
	var state cpuState
	var points batch
	for _, sample := range []idleSample{{c1: 100, stamp: 1000}, {c1: 125, stamp: 1100}, {c1: 1, stamp: 1200}, {c1: 1, stamp: 1200}, {c1: 110, stamp: 1300}} {
		state.collectC1(&points, []cpuRow{{Name: "0,1", PercentC1Time: sample.c1, Timestamp_Sys100NS: sample.stamp}}, Options{})
	}
	if len(points) != 1 {
		t.Fatal(points)
	}
	data, err := points[0].Append(nil)
	if err != nil || !strings.Contains(string(data), "cpu_c1_state_residency_percent=25.000") {
		t.Fatal(string(data), err)
	}
}

func TestTemperatureWindow(t *testing.T) {
	var window temperatureWindow
	window.add([7]byte{0, 127, 255})
	window.add([7]byte{30, 35, 255})
	window.add([7]byte{41, 34})
	if window.count != 2 || window.latest != 41 || window.low != 35 || window.high != 41 || window.sum != 76 {
		t.Fatal(window)
	}
}

func TestCPUOptions(t *testing.T) {
	for mask := range 8 {
		options := Options{PowerstatExtra: mask&1 != 0, Interrupts: mask&2 != 0, Turbostat: mask&4 != 0}
		var state cpuState
		var points batch
		state.collectC1(&points, []cpuRow{{Name: "0,1", Timestamp_Sys100NS: 1000}}, Options{})
		state.collectC1(&points, []cpuRow{{Name: "0,1", Timestamp_Sys100NS: 1100, ProcessorFrequency: 1800, InterruptsPersec: 42, PercentDPCTime: 7}}, options)
		var data []byte
		for _, point := range points {
			data, _ = point.Append(data)
		}
		for key, enabled := range map[string]bool{"cpu_c1_state": true, "cpu_frequency_mhz=1800": options.PowerstatExtra, "windows_cpu_interrupts": options.Interrupts, "dpc_percent=7.000": options.Turbostat} {
			if strings.Contains(string(data), key) != enabled {
				t.Fatalf("%+v: %s: %s", options, key, data)
			}
		}
	}
}

func TestRAPLDisabledRetainsGPU(t *testing.T) {
	var points batch
	var state raplState
	for _, stamp := range []uint64{100, 200} {
		state.sample(&points, []energyMeter{{"RAPL_Package0_PP1", stamp, stamp}, {"RAPL_Package0_DRAM", stamp, stamp}}, true, false)
	}
	if len(points) != 1 || points[0].Measurement != "gpu_power" {
		t.Fatal(points)
	}
}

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
	state.sample(&points, rows, true, true)
	if len(points) != 0 {
		t.Fatal("unexpected initial power")
	}
	for index := range rows {
		rows[index].Time += 360
	}
	rows[0].Energy += 100000000
	state.sample(&points, rows, true, true)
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
	state.sample(&points, rows, false, true)
	if len(points) != 1 || points[0].Tags[0].Value != "pp1" {
		t.Fatal(points)
	}
	points = nil
	state.sample(&points, nil, false, true)
	rows[1].Time++
	state.sample(&points, rows, false, true)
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

func TestMemoryRows(t *testing.T) {
	item := func(name string, value int64) rawCounterItem {
		text, err := windows.UTF16PtrFromString(name)
		if err != nil {
			t.Fatal(err)
		}
		return rawCounterItem{name: text, first: value}
	}
	shared := []rawCounterItem{item("gpu", 1<<34), item("npu", 0)}
	dedicated := []rawCounterItem{item("npu", 8), item("gpu", 0)}
	rows := memoryRows(shared, dedicated)
	if len(rows) != 2 || rows[0] != (memoryRow{"gpu", 1 << 34, 0}) || rows[1] != (memoryRow{"npu", 0, 8}) {
		t.Fatalf("incorrect memory mapping: %+v", rows)
	}
	invalid := item("gpu", 1)
	invalid.status = 0x800007d1
	for _, incomplete := range [][]rawCounterItem{
		shared[:1], {shared[0], shared[0]}, {item("other", 0), shared[1]},
		{invalid, shared[1]}, {item("gpu", -1), shared[1]},
	} {
		if memoryRows(incomplete, dedicated) != nil || memoryRows(dedicated, incomplete) != nil {
			t.Fatal("accepted incomplete memory counters")
		}
	}
}

func TestMemoryCounterMatchesWMI(t *testing.T) {
	for _, object := range []string{"GPU Adapter Memory", "GPU Process Memory"} {
		t.Run(object, func(t *testing.T) {
			counter := openMemoryCounter(object)
			defer counter.close()
			index := func(rows []memoryRow) map[string]memoryRow {
				result := make(map[string]memoryRow, len(rows))
				for _, row := range rows {
					result[strings.ToLower(row.Name)] = row
				}
				return result
			}
			before := index(counter.readPDH())
			if len(before) == 0 {
				t.Skip("no PDH memory counters")
			}
			rows := query[memoryRow](counter.class, "")
			after := index(counter.readPDH())
			matched, stable, common := 0, 0, 0
			for _, row := range rows {
				key := strings.ToLower(row.Name)
				first, ok := before[key]
				if !ok {
					continue
				}
				common++
				if first != after[key] {
					continue
				}
				stable++
				if first.SharedUsage == row.SharedUsage && first.DedicatedUsage == row.DedicatedUsage {
					matched++
				}
			}
			t.Logf("PDH %d, WMI %d, stable %d, matched %d", len(before), len(rows), stable, matched)
			if len(rows) == 0 {
				t.Skip("no WMI memory counters")
			}
			if common == 0 {
				t.Fatal("PDH and WMI instance names differ")
			}
			counter.close()
			if len(counter.read("")) == 0 {
				t.Fatal("missing WMI fallback after closing PDH")
			}
			if stable == 0 {
				t.Skip("no stable memory samples")
			}
			if matched == 0 || matched*10 < stable*9 {
				t.Fatal("GPU memory values differ")
			}
		})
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

func TestEngineCounterMatchesWMI(t *testing.T) {
	counter := openEngineCounter()
	defer counter.close()
	before := counter.read()
	if len(before) == 0 {
		t.Skip("no GPU engine PDH counters")
	}
	index := func(rows []engineRow) map[string]engineRow {
		byName := make(map[string]engineRow)
		for _, row := range rows {
			byName[strings.ToLower(row.Name)] = row
		}
		return byName
	}
	first := index(before)
	rows := query[engineRow](counterPrefix+"GPUEngine", "")
	if len(rows) == 0 {
		t.Skip("no WMI GPU engine counters for comparison")
	}
	last := index(counter.read())
	matched, active := 0, 0
	for _, row := range rows {
		key := strings.ToLower(row.Name)
		low, high := first[key], last[key]
		if low.Name == "" || high.Name == "" || low.RunningTime > high.RunningTime {
			continue
		}
		if row.RunningTime >= low.RunningTime && row.RunningTime <= high.RunningTime && high.Timestamp_Sys100NS > low.Timestamp_Sys100NS {
			matched++
			if row.RunningTime != 0 {
				active++
			}
		}
	}
	t.Logf("PDH/WMI: %d of %d counters matched, %d nonzero", matched, len(rows), active)
	if matched == 0 || matched*10 < len(rows)*9 {
		t.Fatal("GPU counter names or units differ")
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

func TestProcessSnapshot(t *testing.T) {
	state := processState{buffer: make([]byte, 256)}
	for _, row := range state.snapshot() {
		if row.IDProcess != uint32(os.Getpid()) {
			continue
		}
		if row.Name == "" || row.ElapsedTime == 0 || row.ThreadCount == 0 || row.WorkingSet == 0 || row.Timestamp_Sys100NS == 0 {
			t.Fatalf("incomplete process snapshot: %+v", row)
		}
		return
	}
	t.Fatal("current process missing from system snapshot")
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

func TestACPIDisabled(t *testing.T) {
	state := acpiState{unavailable: true}
	var points batch
	state.collect(&points, false)
	if state.unavailable || len(points) != 0 {
		t.Fatal("disabling ACPI should clear the WMI failure without emitting samples")
	}
}

func TestACPIOption(t *testing.T) {
	collector := New()
	defer collector.Close()
	for _, enabled := range []bool{false, true, false} {
		collector.Options.Temperature = enabled
		zones := 0
		for _, point := range collector.Collect() {
			data, err := point.Append(nil)
			if err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(string(data), "thermal_zone,") {
				zones++
			}
		}
		t.Logf("temperature=%t zones=%d", enabled, zones)
		if enabled && zones == 0 {
			t.Skip("no active ACPI thermal zones available")
		}
		if !enabled && zones != 0 {
			t.Fatal("ACPI samples emitted while disabled")
		}
	}
}

func BenchmarkWindowsCollection(bench *testing.B) {
	collector := New()
	defer collector.Close()
	collector.Collect()
	bench.Run("cycle", func(bench *testing.B) {
		for bench.Loop() {
			collector.Collect()
		}
	})
	bench.Run("processes", func(bench *testing.B) {
		for bench.Loop() {
			var points batch
			collector.proc.collect(&points)
		}
	})
	if collector.sensor != nil {
		bench.Run("pmt-temperature", func(bench *testing.B) {
			var window temperatureWindow
			for bench.Loop() {
				window.add(collector.sensor.coreTemperatures())
			}
			if window.count == 0 {
				bench.Skip("no PMT temperature samples")
			}
		})
		bench.Run("pmt-cycle", func(bench *testing.B) {
			collector.Options.PowerstatExtra = true
			for bench.Loop() {
				var points batch
				collector.collectThermal(&points)
				collector.membw.collect(&points, collector.sensor)
				collector.cpu.collectPMT(&points, collector.sensor)
				collector.sensor.collect(&points, collector.gpu != nil, collector.npu != nil)
			}
		})
	}
	if collector.gpu != nil || collector.npu != nil {
		bench.Run("wddm-adapter-memory", func(bench *testing.B) {
			for bench.Loop() {
				var points batch
				collector.collectMemory(&points, collector.memory.read(""))
			}
		})
		bench.Run("wddm-nodes", func(bench *testing.B) {
			for bench.Loop() {
				if collector.gpu != nil {
					for id := range collector.gpu.nodes {
						collector.gpu.nodeUsage(id)
					}
				}
				if collector.npu != nil {
					collector.npu.nodeUsage(0)
				}
			}
		})
	}
	if collector.gpu != nil {
		bench.Run("wddm-pdh", func(bench *testing.B) {
			if len(collector.gpu.engines.read()) == 0 {
				bench.Skip("no PDH engine counters")
			}
			for bench.Loop() {
				collector.gpu.engines.read()
			}
		})
		bench.Run("wddm-client-memory", func(bench *testing.B) {
			fields := make(map[uint32][]lineproto.Field)
			for bench.Loop() {
				clear(fields)
				collector.gpu.collectClientMemory(fields)
			}
			if len(fields) == 0 {
				bench.Skip("no GPU process memory samples")
			}
		})
		bench.Run("gpu-clients", func(bench *testing.B) {
			for bench.Loop() {
				var points batch
				collector.gpu.collectClients(&points, &collector.proc)
			}
		})
	}
}

func TestLocalHost(t *testing.T) {
	state := Collector{cpu: newCPUState()}
	var points batch
	state.cpu.collect(&points, Options{})
	state.acpi.collect(&points, true)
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
