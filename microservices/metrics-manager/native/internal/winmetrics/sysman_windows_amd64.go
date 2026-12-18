package winmetrics

import (
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/open-edge-platform/edge-ai-libraries/microservices/metrics-manager/native/internal/lineproto"
)

var loader = windows.NewLazySystemDLL("ze_loader.dll")

//go:uintptrescapes
func success(proc *windows.LazyProc, args ...uintptr) bool {
	if proc.Find() != nil {
		return false
	}
	status, _, _ := proc.Call(args...)
	return uint32(status) == 0
}

func handles(name string, parent uintptr) []uintptr {
	proc := loader.NewProc(name)
	var count uint32
	query := func(out *uintptr) bool {
		if parent == 0 {
			return success(proc, uintptr(unsafe.Pointer(&count)), uintptr(unsafe.Pointer(out)))
		}
		return success(proc, parent, uintptr(unsafe.Pointer(&count)), uintptr(unsafe.Pointer(out)))
	}
	if !query(nil) || count == 0 || count > 4096 {
		return nil
	}
	values := make([]uintptr, count)
	if !query(&values[0]) || int(count) > len(values) {
		return nil
	}
	return values[:count]
}

type pciAddress struct{ bus, device, function uint32 }

type activity struct{ active, stamp uint64 }

func (now activity) percent(last activity) (float64, bool) {
	if now.stamp <= last.stamp || now.active < last.active || now.active-last.active > now.stamp-last.stamp {
		return 0, false
	}
	return 100 * float64(now.active-last.active) / float64(now.stamp-last.stamp), true
}

type sysman struct {
	fans           []uintptr
	groups         map[string]uintptr
	previous       map[string]activity
	clock          uintptr
	minMHz, maxMHz float64
}

func openSysman(address pciAddress) *sysman {
	if !success(loader.NewProc("zesInit"), 0) {
		return nil
	}
	for _, driver := range handles("zesDriverGet", 0) {
		for _, device := range handles("zesDeviceGet", driver) {
			pci := struct {
				kind, next uintptr
				domain     uint32
				address    pciAddress
				rest       [24]byte
			}{kind: 2}
			if success(loader.NewProc("zesDevicePciGetProperties"), device, uintptr(unsafe.Pointer(&pci))) && pci.domain == 0 && pci.address == address {
				return sysmanDevice(device)
			}
		}
	}
	return nil
}

func sysmanDevice(device uintptr) *sysman {
	result := &sysman{groups: make(map[string]uintptr), previous: make(map[string]activity)}
	result.fans = handles("zesDeviceEnumFans", device)
	names := map[uint32]string{0: "all", 1: "compute", 2: "media", 3: "copy", 12: "render"}
	for _, group := range handles("zesDeviceEnumEngineGroups", device) {
		props := struct {
			kind, next             uintptr
			group, subdevice, tile uint32
		}{kind: 5}
		if success(loader.NewProc("zesEngineGetProperties"), group, uintptr(unsafe.Pointer(&props))) && props.subdevice == 0 && names[props.group] != "" {
			result.groups[names[props.group]] = group
		}
	}
	for _, domain := range handles("zesDeviceEnumFrequencyDomains", device) {
		props := struct {
			kind, next uintptr
			domain     uint32
			_          [12]byte
			min, max   float64
		}{kind: 9}
		if success(loader.NewProc("zesFrequencyGetProperties"), domain, uintptr(unsafe.Pointer(&props))) && props.domain == 0 {
			result.clock, result.minMHz, result.maxMHz = domain, props.min, props.max
			break
		}
	}
	return result
}

var gpuTags = []lineproto.Tag{{Key: "gpu_id", Value: "0"}, {Key: "driver", Value: "WDDM"}}

func throttlePoint(flags uint32) lineproto.Point {
	reasons := [...]string{"average_power", "burst_power", "current_limit", "thermal_limit", "psu_alert", "sw_range", "hw_range", "voltage", "thermal", "power"}
	status := int64(0)
	if flags != 0 {
		status = 1
	}
	fields := []lineproto.Field{lineproto.IntField("status", status)}
	for bit, reason := range reasons {
		fields = append(fields, lineproto.IntField(reason, int64((flags>>bit)&1)))
	}
	return lineproto.Point{Measurement: "gpu_throttle", Tags: append(gpuTags, tag("tile", "gt0")), Fields: fields}
}

func (device *sysman) points() []lineproto.Point {
	if device == nil {
		return nil
	}
	var points []lineproto.Point
	for name, group := range device.groups {
		var sample activity
		if !success(loader.NewProc("zesEngineGetActivity"), group, uintptr(unsafe.Pointer(&sample))) {
			delete(device.previous, name)
			continue
		}
		last, exists := device.previous[name]
		device.previous[name] = sample
		if percent, valid := sample.percent(last); exists && valid {
			points = append(points, lineproto.Point{Measurement: "gpu_sysman", Tags: append(gpuTags, lineproto.Tag{Key: "group", Value: name}), Fields: []lineproto.Field{lineproto.FixedFloatField("usage_percent", percent, 3)}})
		}
	}
	if device.clock == 0 {
		return points
	}
	state := struct {
		kind, next                                 uintptr
		voltage, requested, tdp, efficient, actual float64
		flags                                      uint32
	}{kind: 0x1b}
	if !success(loader.NewProc("zesFrequencyGetState"), device.clock, uintptr(unsafe.Pointer(&state))) {
		state.actual, state.requested = 0, 0
	} else {
		points = append(points, throttlePoint(state.flags))
	}
	var fields []lineproto.Field
	for name, value := range map[string]float64{"min_freq_hz": device.minMHz, "max_freq_hz": device.maxMHz, "act_freq_hz": state.actual, "cur_freq_hz": state.requested} {
		if value > 0 {
			fields = append(fields, lineproto.IntField(name, int64(value*1e6)))
		}
	}
	if len(fields) > 0 {
		points = append(points, lineproto.Point{Measurement: "gpu_frequency", Tags: append(gpuTags, lineproto.Tag{Key: "tile", Value: "gt0"}), Fields: fields})
	}
	return points
}
