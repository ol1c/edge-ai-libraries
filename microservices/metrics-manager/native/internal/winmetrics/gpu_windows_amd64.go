package winmetrics

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/open-edge-platform/edge-ai-libraries/microservices/metrics-manager/native/internal/lineproto"
)

type gpuState struct {
	*adapter
	sysman  *sysman
	nodes   map[uint32]string
	clients map[string]clientTime
	meter   energyMeter
	shared  uint64
}

type energyMeter struct{ Energy, Time uint64 }
type clientTime struct {
	activity
	start uint64
}
type engineRow struct {
	Name                            string
	RunningTime, Timestamp_Sys100NS uint64
}

func collectGPUTemperature(points *batch, temps [8]byte) {
	if temps[7] > 0 && temps[7] < 127 {
		points.add("gpu_temperature", gpuTags, lineproto.IntField("temperature_c", int64(temps[7])))
	}
}

func openGPU() *gpuState {
	device := openAdapter("{4d36e968-e325-11ce-bfc1-08002be10318}", "B0A0")
	if device == nil {
		return nil
	}
	return &gpuState{
		adapter: device, sysman: openSysman(device.address),
		nodes: make(map[uint32]string), shared: device.sharedMemoryLimit(),
	}
}

func clientID(name, prefix string) (uint32, string, bool) {
	if !strings.HasPrefix(name, "pid_") {
		return 0, "", false
	}
	text, rest, ok := strings.Cut(name[4:], "_")
	if !ok || len(rest) < len(prefix) || !strings.EqualFold(rest[:len(prefix)], prefix) {
		return 0, "", false
	}
	pid, err := strconv.ParseUint(text, 10, 32)
	return uint32(pid), rest[len(prefix):], err == nil
}

var engineName = regexp.MustCompile(`^_eng_(\d+)_engtype_([a-zA-Z0-9]*)$`)

func (gpu *gpuState) collectClients(points *batch, processes map[uint32]process) {
	filter := "WHERE Name LIKE '%" + gpu.prefix
	current := make(map[string]clientTime)
	busiest := make(map[uint32]float64)
	for _, row := range query[engineRow](counterPrefix+"GPUEngine", filter+"_eng_%'") {
		pid, suffix, ok := clientID(row.Name, gpu.prefix)
		if !ok {
			continue
		}
		match := engineName.FindStringSubmatch(suffix)
		if match == nil {
			continue
		}
		id, err := strconv.ParseUint(match[1], 10, 32)
		if err != nil {
			continue
		}
		name := match[2]
		if name == "" {
			name = "node"
		}
		gpu.nodes[uint32(id)] = name + "-" + match[1]
		proc, exists := processes[pid]
		if !exists {
			continue
		}
		sample := clientTime{activity{row.RunningTime, row.Timestamp_Sys100NS}, proc.ElapsedTime}
		current[row.Name] = sample
		last, exists := gpu.clients[row.Name]
		if !exists || last.start != sample.start {
			continue
		}
		if percent, ok := sample.percent(last.activity); ok {
			busiest[pid] = max(busiest[pid], percent)
		}
	}
	gpu.clients = current
	fields := make(map[uint32][]lineproto.Field)
	for pid, usage := range busiest {
		fields[pid] = []lineproto.Field{number("engine_busiest", usage)}
	}
	gpu.collectClientMemory(fields)
	for pid, values := range fields {
		if proc, ok := processes[pid]; ok {
			points.add("gpu_client", append(gpuTags, tag("pid", strconv.Itoa(int(pid))), tag("comm", proc.Name)), values...)
		}
	}
}

func (gpu *gpuState) collect(points *batch, processes map[uint32]process) {
	*points = append(*points, gpu.sysman.points()...)
	gpu.collectClients(points, processes)
	for id, name := range gpu.nodes {
		if percent, ok := gpu.nodeUsage(id); ok {
			points.add("gpu_engine_usage", append(gpuTags, tag("engine", name)), number("usage", percent))
		}
	}
	meters := query[energyMeter]("Win32_PerfRawData_PowerMeterCounter_EnergyMeter", "WHERE Name='RAPL_Package0_PP1'")
	if len(meters) != 1 {
		gpu.meter = energyMeter{}
		return
	}
	last, now := gpu.meter, meters[0]
	gpu.meter = now
	if last.Time > 0 && now.Time > last.Time && now.Energy >= last.Energy {
		watts := float64(now.Energy-last.Energy) * 3.6e-6 / float64(now.Time-last.Time)
		points.add("gpu_power", append(gpuTags, tag("type", "gpu_cur_power")), lineproto.FixedFloatField("power_w", watts, 4))
	}
}
