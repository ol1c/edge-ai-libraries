package winmetrics

import (
	"log"

	"github.com/open-edge-platform/edge-ai-libraries/microservices/metrics-manager/native/internal/lineproto"
	"github.com/yusufpapurcu/wmi"
	"golang.org/x/sys/windows"
)

const counterPrefix = "Win32_PerfRawData_GPUPerformanceCounters_"

type batch []lineproto.Point

func (points *batch) add(name string, tags []lineproto.Tag, fields ...lineproto.Field) {
	if len(fields) != 0 {
		*points = append(*points, lineproto.Point{Measurement: name, Tags: tags, Fields: fields})
	}
}

func tag(key, value string) lineproto.Tag { return lineproto.Tag{Key: key, Value: value} }
func number(key string, value float64) lineproto.Field {
	return lineproto.FixedFloatField(key, value, 3)
}

func query[Row any](class, filter string) []Row {
	var rows []Row
	if err := wmi.Query(wmi.CreateQuery(&rows, filter, class), &rows); err != nil {
		log.Printf("%s: %v", class, err)
		return nil
	}
	return rows
}

type Collector struct {
	Options Options
	cpu     cpuState
	proc    processState
	acpi    acpiState
	rapl    raplState
	membw   membwState
	gpu     *gpuState
	npu     *npuState
	memory  memoryCounter
	sensor  *pmt
	thermal *thermalSampler
}

func New() *Collector {
	collector := &Collector{cpu: newCPUState(), npu: openNPU(), gpu: openGPU(), sensor: openPMT()}
	if collector.gpu != nil || collector.npu != nil {
		collector.memory = openMemoryCounter("GPU Adapter Memory")
	}
	return collector
}

func (collector *Collector) Close() {
	collector.memory.close()
	if collector.thermal != nil {
		collector.thermal.stop()
	}
	if collector.gpu != nil {
		collector.gpu.close()
	}
	if collector.npu != nil {
		collector.npu.close()
	}
	if collector.sensor != nil {
		windows.CloseHandle(collector.sensor.file)
	}
}

func (collector *Collector) Collect() []lineproto.Point {
	var points batch
	collector.proc.collect(&points)
	collector.cpu.collect(&points, collector.Options)
	collector.acpi.collect(&points, collector.Options.Temperature)
	gpu, npu := collector.gpu, collector.npu
	collector.rapl.collect(&points, gpu != nil, collector.Options.RAPL)
	if collector.sensor != nil {
		collector.collectThermal(&points)
		collector.membw.collect(&points, collector.sensor)
		collector.cpu.collectPMT(&points, collector.sensor)
		collector.sensor.collect(&points, gpu != nil, npu != nil)
	}
	if npu != nil {
		npu.collect(&points, collector.sensor != nil)
	}
	if gpu != nil {
		gpu.collect(&points, &collector.proc)
	}
	if gpu != nil || npu != nil {
		collector.collectMemory(&points, collector.memory.read(""))
	}
	return points
}
