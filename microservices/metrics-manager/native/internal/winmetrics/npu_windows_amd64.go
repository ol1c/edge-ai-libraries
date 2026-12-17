package winmetrics

import (
	"encoding/binary"
	"strings"
	"unsafe"

	"github.com/open-edge-platform/edge-ai-libraries/microservices/metrics-manager/native/internal/lineproto"
	"golang.org/x/sys/windows"
)

type npuState struct {
	*adapter
	maxTiles, maxClock uint32
}

func openNPU() *npuState {
	device := openAdapter("{f01a9d53-3ff6-48d2-9f97-c8a7004be10c}", "B03E")
	if device == nil {
		return nil
	}
	engines := query[struct{ Name string }](counterPrefix+"GPUEngine", "WHERE Name LIKE '%"+device.prefix+"%'")
	if len(engines) == 0 {
		device.close()
		return nil
	}
	for _, engine := range engines {
		_, suffix, found := strings.Cut(engine.Name, "_luid_")
		if !found || !strings.EqualFold("luid_"+suffix, device.prefix+"_eng_0_engtype_Neural") {
			device.close()
			return nil
		}
	}
	state := &npuState{adapter: device}
	state.limits()
	return state
}

func (device *npuState) limits() {
	if !success(loader.NewProc("zeInit"), 2) {
		return
	}
	drivers := handles("zeDriverGet", 0)
	if len(drivers) != 1 {
		return
	}
	devices := handles("zeDeviceGet", drivers[0])
	if len(devices) != 1 {
		return
	}
	props := [92]uint32{3}
	if success(loader.NewProc("zeDeviceGetProperties"), devices[0], uintptr(unsafe.Pointer(&props))) && props[4] == 5 && props[5] == 0x8086 && props[6] == 0xb03e {
		device.maxClock, device.maxTiles = props[9], props[18]
	}
}

func powerState(data []byte) (int64, bool) {
	if len(data) < 8 || int(binary.LittleEndian.Uint32(data)) != len(data) {
		return 0, false
	}
	state := int64(binary.LittleEndian.Uint32(data[4:])) - 1
	return state, state >= 0 && state <= 3
}

func (device *npuState) collect(points *batch, hasPMT bool) {
	var fields []lineproto.Field
	if device.maxTiles > 0 {
		fields = append(fields, lineproto.IntField("max_tiles", int64(device.maxTiles)))
	}
	value, _ := device.set.DeviceRegistryProperty(device.info, windows.SPDRP_DEVICE_POWER_DATA)
	data, _ := value.([]byte)
	if state, ok := powerState(data); ok {
		fields = append(fields, lineproto.IntField("pnp_power_state", state))
	}
	usage, valid := device.nodeUsage(0)
	if valid {
		fields = append(fields, number("utilization", usage))
	}
	var clocks [7]uint64
	if device.read(61, unsafe.Pointer(&clocks), 56) {
		hz, limit := clocks[1], clocks[2]
		if limit == 0 {
			limit = uint64(device.maxClock)
		}
		if limit > 0 {
			fields = append(fields, lineproto.IntField("frequency_max_hz", int64(limit)))
		}
		if (hz > 0 || limit > 0 && valid && usage == 0) && (limit == 0 || hz <= limit) && (device.maxClock == 0 || hz <= uint64(device.maxClock)) {
			fields = append(fields, lineproto.IntField("frequency_hz", int64(hz)))
		}
	}
	var perf [16]uint32
	if !hasPMT && device.read(62, unsafe.Pointer(&perf), 64) && perf[14] > 0 && perf[14] < 2000 {
		fields = append(fields, number("temperature_c", float64(perf[14])/10))
	}
	points.add("npu", nil, fields...)
}

func collectNPUTemperature(points *batch, temps [8]byte) {
	if temps[4] > 0 && temps[4] < 127 {
		points.add("npu", nil, lineproto.IntField("temperature_c", int64(temps[4])))
	}
}

func (sensor *pmt) collectTileConfig(points *batch) {
	if config, ok := sensor.container(3); ok {
		points.add("npu", nil, lineproto.IntField("tile_config", int64(config[2])))
	}
}

func (sensor *pmt) collectNPURates(points *batch, energy uint64, transfers uint32, seconds float64) {
	if energy >= sensor.npuEnergy {
		points.add("npu", nil, number("power_w", float64(energy-sensor.npuEnergy)/16384/seconds))
	}
	points.add("npu", nil, lineproto.FixedFloatField("bandwidth_bytes_per_second", float64(transfers-sensor.transfers)*1024/seconds, 0))
}
