package winmetrics

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"github.com/open-edge-platform/edge-ai-libraries/microservices/metrics-manager/native/internal/lineproto"
	"github.com/yusufpapurcu/wmi"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

type core struct {
	name                  string
	id, cache, efficiency byte
}
type cpuTimes struct{ idle, system, user uint64 }
type cpuState struct {
	classes   map[string]string
	previous  map[string]cpuTimes
	idle      map[string]idleSample
	nominal   map[string]uint32
	maxMHz    uint32
	residency [16]uint64
	lastC0    time.Time
	xtal      uint32
}

func newCPUState() cpuState {
	state := cpuState{classes: coreClasses()}
	if len(state.classes) != 16 {
		return state
	}
	var rows [16]struct{ number, maxMHz, currentMHz, limitMHz, maxIdle, idle uint32 }
	proc := windows.NewLazySystemDLL("powrprof.dll").NewProc("CallNtPowerInformation")
	if !success(proc, 11, 0, 0, uintptr(unsafe.Pointer(&rows)), unsafe.Sizeof(rows)) {
		return state
	}
	nominal := make(map[string]uint32)
	for index, row := range rows {
		class := state.classes["0,"+strconv.Itoa(index)]
		if row.number != uint32(index) || row.maxMHz == 0 || class == "" || nominal[class] != 0 && nominal[class] != row.maxMHz {
			return state
		}
		nominal[class] = row.maxMHz
	}
	state.nominal = nominal
	var firmware []struct{ SMBiosData []byte }
	if wmi.QueryNamespace(wmi.CreateQuery(&firmware, "", "MSSmBios_RawSMBiosTables"), &firmware, `root\wmi`) == nil && len(firmware) == 1 {
		state.maxMHz = processorMaxMHz(firmware[0].SMBiosData)
	}
	return state
}

func processorMaxMHz(data []byte) uint32 {
	var maximum uint32
	for len(data) >= 4 {
		kind, size := data[0], int(data[1])
		if size < 4 || size > len(data) {
			return 0
		}
		if kind == 127 {
			return maximum
		}
		if kind == 4 {
			if size < 22 || maximum != 0 {
				return 0
			}
			maximum = uint32(binary.LittleEndian.Uint16(data[20:22]))
		}
		end := bytes.Index(data[size:], []byte{0, 0})
		if end < 0 {
			return 0
		}
		data = data[size+end+2:]
	}
	return 0
}

var platformTags = readPlatformTags()

func readPlatformTags() []lineproto.Tag {
	version := windows.RtlGetVersion()
	tags := []lineproto.Tag{tag("arch", runtime.GOARCH), tag("kernel", fmt.Sprintf("NT %d.%d.%d", version.MajorVersion, version.MinorVersion, version.BuildNumber))}
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `HARDWARE\DESCRIPTION\System\CentralProcessor\0`, registry.QUERY_VALUE)
	if err != nil {
		return tags
	}
	defer key.Close()
	model, _, err := key.GetStringValue("ProcessorNameString")
	if model = strings.Join(strings.Fields(model), " "); err == nil && model != "" {
		tags = append(tags, tag("model", model))
	}
	return tags
}

func coreClasses() map[string]string {
	var model string
	for _, label := range platformTags {
		if label.Key == "model" {
			model = label.Value
		}
	}
	if !regexp.MustCompile(`Intel.*Core.*Ultra 7 356H\b`).MatchString(model) {
		return nil
	}
	proc := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetSystemCpuSetInformation")
	if proc.Find() != nil {
		return nil
	}
	var size uint32
	proc.Call(0, 0, uintptr(unsafe.Pointer(&size)), 0, 0)
	if size == 0 || size > 1<<20 {
		return nil
	}
	data := make([]byte, size)
	ok, _, _ := proc.Call(uintptr(unsafe.Pointer(&data[0])), uintptr(size), uintptr(unsafe.Pointer(&size)), 0, 0)
	if ok == 0 || int(size) > len(data) {
		return nil
	}
	var cores []core
	for data = data[:size]; len(data) > 0; {
		if len(data) < 8 {
			return nil
		}
		length := binary.LittleEndian.Uint32(data)
		if length < 8 || int(length) > len(data) {
			return nil
		}
		if binary.LittleEndian.Uint32(data[4:]) == 0 && length >= 32 {
			if binary.LittleEndian.Uint16(data[12:]) != 0 {
				return nil
			}
			cores = append(cores, core{"0," + strconv.Itoa(int(data[14])), data[15], data[16], data[18]})
		}
		data = data[length:]
	}
	return classify(cores)
}

var expectedCounts = map[string]int{"P": 4, "E": 8, "LPE": 4}

func classify(cores []core) map[string]string {
	if len(cores) != 16 {
		return nil
	}
	seen := make(map[byte]bool)
	var shared byte
	for _, cpu := range cores {
		if seen[cpu.id] || cpu.efficiency > 1 {
			return nil
		}
		seen[cpu.id] = true
		if cpu.efficiency == 1 {
			shared = cpu.cache
		}
	}
	classes := make(map[string]string)
	counts := make(map[string]int)
	for _, cpu := range cores {
		class := "E"
		if cpu.efficiency == 1 {
			if cpu.cache != shared {
				return nil
			}
			class = "P"
		} else if cpu.cache != shared {
			class = "LPE"
		}
		classes[cpu.name] = class
		counts[class]++
	}
	if len(classes) != 16 {
		return nil
	}
	for key, want := range expectedCounts {
		if counts[key] != want {
			return nil
		}
	}
	return classes
}

type cpuRow struct {
	Name                                                    string
	ProcessorFrequency                                      uint32
	InterruptsPersec                                        uint32
	PercentInterruptTime, PercentDPCTime                    uint64
	PercentC1Time, Timestamp_Sys100NS                       uint64
	PercentIdleTime, PercentPrivilegedTime, PercentUserTime uint64
}

type idleSample struct {
	c1, stamp, irq, dpc, idle uint64
}

func (state *cpuState) collectC1(points *batch, rows []cpuRow, options Options) {
	current := make(map[string]idleSample, len(rows))
	for _, row := range rows {
		if !strings.Contains(row.Name, ",") || strings.Contains(row.Name, "_Total") || row.Timestamp_Sys100NS == 0 {
			continue
		}
		labels := []lineproto.Tag{tag("cpu_id", row.Name)}
		if options.PowerstatExtra && row.ProcessorFrequency > 0 {
			points.add("powerstat_core", labels, lineproto.IntField("cpu_frequency_mhz", int64(row.ProcessorFrequency)))
		}
		if options.Interrupts {
			points.add("windows_cpu_interrupts", labels, lineproto.IntField("total", int64(row.InterruptsPersec)))
		}
		last, ok := state.idle[row.Name]
		current[row.Name] = idleSample{row.PercentC1Time, row.Timestamp_Sys100NS, row.PercentInterruptTime, row.PercentDPCTime, row.PercentIdleTime}
		if options.Turbostat && ok && row.Timestamp_Sys100NS > last.stamp && row.PercentInterruptTime >= last.irq && row.PercentDPCTime >= last.dpc {
			elapsed := row.Timestamp_Sys100NS - last.stamp
			irq, dpc := row.PercentInterruptTime-last.irq, row.PercentDPCTime-last.dpc
			if irq <= elapsed && dpc <= elapsed && row.PercentIdleTime >= last.idle && row.PercentIdleTime-last.idle <= elapsed {
				busy := elapsed - (row.PercentIdleTime - last.idle)
				points.add("windows_cpu_diagnostics", labels, number("busy_percent", 100*float64(busy)/float64(elapsed)), number("interrupt_percent", 100*float64(irq)/float64(elapsed)), number("dpc_percent", 100*float64(dpc)/float64(elapsed)))
			}
		}
		if !ok || row.Timestamp_Sys100NS <= last.stamp || row.PercentC1Time < last.c1 {
			continue
		}
		delta, elapsed := row.PercentC1Time-last.c1, row.Timestamp_Sys100NS-last.stamp
		if delta <= elapsed {
			points.add("powerstat_core", []lineproto.Tag{tag("cpu", row.Name), tag("source", "windows")}, number("cpu_c1_state_residency_percent", 100*float64(delta)/float64(elapsed)))
		}
	}
	state.idle = current
}

func (state *cpuState) collect(points *batch, options Options) {
	points.add("platform", platformTags, lineproto.IntField("logical_cpus", int64(runtime.NumCPU())))
	if base := state.nominal["P"]; base > 0 {
		points.add("powerstat_package", []lineproto.Tag{tag("package_id", "0")}, lineproto.IntField("cpu_base_frequency_mhz", int64(base)))
	}
	rows := query[cpuRow]("Win32_PerfRawData_Counters_ProcessorInformation", "")
	state.collectC1(points, rows, options)
	times := make(map[string]cpuTimes)
	counts := make(map[string]int)
	mhz := make(map[string]uint64)
	missing := make(map[string]bool)
	for _, row := range rows {
		if !strings.Contains(row.Name, ",") || strings.Contains(row.Name, "_Total") {
			continue
		}
		class := state.classes[row.Name]
		for _, group := range []string{"total", class} {
			if group == "" {
				continue
			}
			counts[group]++
			mhz[group] += uint64(row.ProcessorFrequency)
			if row.ProcessorFrequency == 0 {
				missing[group] = true
			}
		}
		if class == "" {
			continue
		}
		sum := times[class]
		sum.idle += row.PercentIdleTime
		sum.system += row.PercentPrivilegedTime
		sum.user += row.PercentUserTime
		times[class] = sum
	}
	if total := counts["total"]; total > 0 && !missing["total"] {
		points.add("cpu_frequency", nil, lineproto.FloatField("avg_frequency_hz", float64(mhz["total"])*1e6/float64(total)))
	}
	for name, current := range times {
		count := counts[name]
		if count != expectedCounts[name] {
			delete(times, name)
			continue
		}
		fields := []lineproto.Field{lineproto.IntField("cores", int64(count))}
		if nominal := state.nominal[name]; nominal > 0 {
			fields = append(fields, lineproto.IntField("nominal_frequency_hz", int64(nominal)*1e6))
		}
		if !missing[name] {
			fields = append(fields, lineproto.FloatField("frequency_avg_hz", float64(mhz[name])*1e6/float64(count)))
		}
		if last, ok := state.previous[name]; ok && current.idle >= last.idle && current.system >= last.system && current.user >= last.user {
			idle, system, user := current.idle-last.idle, current.system-last.system, current.user-last.user
			if total := float64(idle + system + user); total > 0 {
				fields = append(fields, number("usage_idle", 100*float64(idle)/total), number("usage_system", 100*float64(system)/total), number("usage_user", 100*float64(user)/total))
			}
		}
		points.add("cpu_core_class", []lineproto.Tag{tag("class", name), tag("source", "heuristic")}, fields...)
	}
	state.previous = times
}

func (state *cpuState) collectPMT(points *batch, sensor *pmt) {
	if len(state.classes) != len(state.residency) {
		return
	}
	for half := range 2 {
		ratios, ok := sensor.container(uint32(22 + half))
		if !ok {
			continue
		}
		if half == 0 && state.maxMHz > state.nominal["P"] && uint32(max(ratios[0], ratios[1], ratios[2], ratios[3]))*100 == state.maxMHz {
			points.add("powerstat_package", []lineproto.Tag{tag("package_id", "0"), tag("hybrid", "primary"), tag("active_cores", "1"), tag("source", "smbios_pmt")}, lineproto.IntField("max_turbo_frequency_mhz", int64(state.maxMHz)))
		}
		for index, ratio := range ratios {
			if ratio > 0 && ratio != 255 {
				points.add("cpu_core", []lineproto.Tag{tag("pmt_core", strconv.Itoa(half*8+index))}, lineproto.IntField("allowed_frequency_hz", int64(ratio)*100000000))
			}
		}
	}
	if state.xtal == 0 {
		config, ok := sensor.container(0)
		if !ok {
			return
		}
		state.xtal = [4]uint32{24000000, 19200000, 38400000, 25000000}[config[4]&3]
	}
	var counters [16]uint64
	for index := range counters {
		data, ok := sensor.container(uint32(164 + index))
		if !ok {
			state.lastC0 = time.Time{}
			return
		}
		counters[index] = binary.LittleEndian.Uint64(data[:])
	}
	state.sampleC0(points, counters, time.Now())
}

func (state *cpuState) sampleC0(points *batch, counters [16]uint64, now time.Time) {
	previous, last := state.residency, state.lastC0
	state.residency, state.lastC0 = counters, now
	ticks := now.Sub(last).Seconds() * float64(state.xtal)
	if last.IsZero() || ticks <= 0 {
		return
	}
	for index, value := range counters {
		if value < previous[index] {
			continue
		}
		percent := 100 * float64(value-previous[index]) / ticks
		if percent <= 100 {
			points.add("powerstat_core", []lineproto.Tag{tag("pmt_core", strconv.Itoa(index)), tag("source", "pmt")}, number("cpu_c0_state_residency_percent", percent))
		}
	}
}

func (sensor *pmt) coreTemperatures() [7]byte {
	cores, okC := sensor.container(16)
	modules, okM := sensor.container(17)
	if !okC || !okM {
		return [7]byte{}
	}
	return [7]byte{cores[1], cores[3], cores[5], cores[7], modules[1], modules[3], modules[5]}
}
