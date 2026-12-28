package winmetrics

import (
	"regexp"
	"strconv"
	"strings"
	"unsafe"

	"github.com/open-edge-platform/edge-ai-libraries/microservices/metrics-manager/native/internal/lineproto"
)

type gpuState struct {
	*adapter
	sysman       *sysman
	engines      *engineCounter
	clientMemory memoryCounter
	usingWMI     bool
	nodes        map[uint32]string
	clients      map[string]clientTime
	shared       uint64
	dedicated    uint64
	maxFanRPM    uint32
}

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
	dedicated, shared := device.memoryLimits()
	var caps [10]uint32
	var maxFanRPM uint32
	if device.read(63, unsafe.Pointer(&caps), uint32(unsafe.Sizeof(caps))) {
		maxFanRPM = caps[6]
	}
	return &gpuState{
		adapter:      device,
		sysman:       openSysman(device.address),
		engines:      openEngineCounter(),
		clientMemory: openMemoryCounter("GPU Process Memory"),
		nodes:        make(map[uint32]string),
		shared:       shared,
		dedicated:    dedicated,
		maxFanRPM:    maxFanRPM,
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

func (gpu *gpuState) close() {
	gpu.engines.close()
	gpu.clientMemory.close()
	gpu.adapter.close()
}

func (gpu *gpuState) collectClients(points *batch, processes *processState) {
	rows := gpu.engines.read()
	useWMI := len(rows) == 0
	if useWMI != gpu.usingWMI {
		gpu.clients = nil
		gpu.usingWMI = useWMI
	}
	if useWMI {
		rows = query[engineRow](counterPrefix+"GPUEngine", "WHERE Name LIKE '%"+gpu.prefix+"_eng_%'")
	}
	fields := gpu.sampleEngines(points, processes.processes, rows)
	gpu.collectClientMemory(fields)
	for pid, values := range fields {
		if proc, ok := processes.processes[pid]; ok {
			if cpu, valid := processes.cpu[pid]; valid {
				values = append(values, number("cpu", cpu))
			}
			points.add("gpu_client", append(gpuTags, tag("pid", strconv.Itoa(int(pid))), tag("comm", proc.Name)), values...)
		}
	}
}

func (gpu *gpuState) sampleEngines(points *batch, processes map[uint32]process, rows []engineRow) map[uint32][]lineproto.Field {
	current := make(map[string]clientTime)
	busiest := make(map[uint32]float64)
	for _, row := range rows {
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
			tags := append(gpuTags, tag("pid", strconv.Itoa(int(pid))), tag("comm", proc.Name), tag("engine", gpu.nodes[uint32(id)]))
			points.add("gpu_client_node", tags, number("usage_percent", percent))
		}
	}
	gpu.clients = current
	fields := make(map[uint32][]lineproto.Field)
	for pid, usage := range busiest {
		fields[pid] = []lineproto.Field{number("engine_busiest", usage)}
	}
	return fields
}

func (gpu *gpuState) collectFans(points *batch) {
	if gpu.sysman != nil && len(gpu.sysman.fans) > 0 {
		for index, fan := range gpu.sysman.fans {
			var rpm int32
			if success(loader.NewProc("zesFanGetState"), fan, 0, uintptr(unsafe.Pointer(&rpm))) && rpm >= 0 {
				points.add("gpu_fan", append(gpuTags, tag("fan", strconv.Itoa(index))), number("speed_hz", float64(rpm)/60))
			}
		}
		return
	}
	var perf [16]uint32
	if gpu.maxFanRPM > 0 && gpu.read(62, unsafe.Pointer(&perf), uint32(unsafe.Sizeof(perf))) && perf[12] <= gpu.maxFanRPM {
		points.add("gpu_fan", append(gpuTags, tag("fan", "adapter")), number("speed_hz", float64(perf[12])/60))
	}
}

func (gpu *gpuState) collect(points *batch, processes *processState) {
	gpu.collectFans(points)
	*points = append(*points, gpu.sysman.points()...)
	gpu.collectClients(points, processes)
	for id, name := range gpu.nodes {
		if percent, ok := gpu.nodeUsage(id); ok {
			points.add("gpu_engine_usage", append(gpuTags, tag("engine", name)), number("usage", percent))
		}
	}
}
