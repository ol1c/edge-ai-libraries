package winmetrics

import (
	"log"
	"strings"

	"github.com/open-edge-platform/edge-ai-libraries/microservices/metrics-manager/native/internal/lineproto"
	"github.com/yusufpapurcu/wmi"
)

type acpiState struct {
	unavailable bool
}

func (state *acpiState) collect(points *batch, enabled bool) {
	if !enabled {
		state.unavailable = false
		return
	}
	if state.unavailable {
		return
	}
	var zones []struct {
		InstanceName       string
		Active             bool
		CurrentTemperature uint32
	}
	if err := wmi.QueryNamespace(wmi.CreateQuery(&zones, "", "MSAcpi_ThermalZoneTemperature"), &zones, `root\wmi`); err != nil {
		state.unavailable = true
		log.Printf("ACPI: %v", err)
		return
	}
	for _, zone := range zones {
		sep := strings.LastIndexByte(zone.InstanceName, '\\')
		if zone.Active && sep >= 0 && sep+1 < len(zone.InstanceName) && zone.CurrentTemperature > 0 && zone.CurrentTemperature < 65535 {
			points.add("thermal_zone", []lineproto.Tag{tag("zone", zone.InstanceName[sep+1:])}, lineproto.FixedFloatField("temperature_c", (float64(zone.CurrentTemperature)-2731.5)/10, 2))
		}
	}
}
