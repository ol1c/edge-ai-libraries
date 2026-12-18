package winmetrics

import (
	"encoding/binary"
	"fmt"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"unsafe"

	"github.com/open-edge-platform/edge-ai-libraries/microservices/metrics-manager/native/internal/lineproto"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

type core struct {
	name                  string
	id, cache, efficiency byte
}
type cpuTimes struct{ idle, system, user uint64 }
type cpuState struct {
	classes  map[string]string
	previous map[string]cpuTimes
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
	PercentIdleTime, PercentPrivilegedTime, PercentUserTime uint64
}

func (state *cpuState) collect(points *batch) {
	points.add("platform", platformTags, lineproto.IntField("logical_cpus", int64(runtime.NumCPU())))
	rows := query[cpuRow]("Win32_PerfRawData_Counters_ProcessorInformation", "")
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

func (sensor *pmt) collectCoreTemperature(points *batch) {
	cores, okC := sensor.container(16)
	modules, okM := sensor.container(17)
	var hottest byte
	for _, temp := range []byte{cores[1], cores[3], cores[5], cores[7], modules[1], modules[3], modules[5]} {
		if temp < 127 {
			hottest = max(hottest, temp)
		}
	}
	if okC && okM && hottest > 0 {
		points.add("cpu_core_temperature", nil, lineproto.IntField("max_c", int64(hottest)))
	}
}
