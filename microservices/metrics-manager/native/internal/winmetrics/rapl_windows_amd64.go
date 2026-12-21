package winmetrics

import (
	"strings"

	"github.com/open-edge-platform/edge-ai-libraries/microservices/metrics-manager/native/internal/lineproto"
)

type energyMeter struct {
	Name         string
	Energy, Time uint64
}

type raplState struct {
	previous map[string]energyMeter
}

func (state *raplState) collect(points *batch, hasGPU, enabled bool) {
	filter := ""
	if !enabled {
		if !hasGPU {
			state.previous = nil
			return
		}
		filter = "WHERE Name = 'RAPL_Package0_PP1'"
	}
	rows := query[energyMeter]("Win32_PerfRawData_PowerMeterCounter_EnergyMeter", filter)
	state.sample(points, rows, hasGPU, enabled)
}

func (state *raplState) sample(points *batch, rows []energyMeter, hasGPU, enabled bool) {
	current := make(map[string]energyMeter, 4)
	for _, row := range rows {
		var domain string
		switch strings.ToUpper(row.Name) {
		case "RAPL_PACKAGE0_PKG":
			domain = "package-0"
		case "RAPL_PACKAGE0_PP0":
			domain = "pp0"
		case "RAPL_PACKAGE0_PP1":
			domain = "pp1"
		case "RAPL_PACKAGE0_DRAM":
			domain = "dram"
		default:
			continue
		}
		current[domain] = row
		last := state.previous[domain]
		if last.Time == 0 || row.Time <= last.Time || row.Energy < last.Energy {
			continue
		}
		watts := float64(row.Energy-last.Energy) * 3.6e-6 / float64(row.Time-last.Time)
		power := lineproto.FixedFloatField("power_w", watts, 4)
		if enabled {
			points.add("rapl_power", []lineproto.Tag{tag("domain", domain)}, power)
		}
		if domain == "pp1" && hasGPU {
			points.add("gpu_power", append(gpuTags, tag("type", "gpu_cur_power")), power)
		}
		if enabled && domain == "dram" {
			points.add("powerstat_package", []lineproto.Tag{tag("package_id", "0")}, lineproto.FixedFloatField("current_dram_power_consumption_watts", watts, 4))
		}
	}
	state.previous = current
}
