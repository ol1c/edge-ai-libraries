package winmetrics

import (
	"strings"
	"unsafe"

	"github.com/open-edge-platform/edge-ai-libraries/microservices/metrics-manager/native/internal/lineproto"
	"golang.org/x/sys/windows"
)

type memoryRow struct {
	Name                        string
	SharedUsage, DedicatedUsage uint64
}

type memoryCounter struct {
	*pdhQuery
	class string
}

func openMemoryCounter(object string) memoryCounter {
	path := `\` + object + `(*)\`
	return memoryCounter{
		pdhQuery: openPDH(path+"Shared Usage", path+"Dedicated Usage"),
		class:    counterPrefix + strings.ReplaceAll(object, " ", ""),
	}
}

func (counter memoryCounter) readPDH() []memoryRow {
	if !counter.collect() {
		return nil
	}
	return memoryRows(counter.counters[0].read(), counter.counters[1].read())
}

func memoryRows(shared, dedicated []rawCounterItem) []memoryRow {
	if len(shared) == 0 || len(shared) != len(dedicated) {
		return nil
	}
	byName := make(map[string]uint64, len(dedicated))
	for _, item := range dedicated {
		if !item.valid() {
			return nil
		}
		byName[windows.UTF16PtrToString(item.name)] = uint64(item.first)
	}
	rows := make([]memoryRow, 0, len(shared))
	for _, item := range shared {
		if !item.valid() {
			return nil
		}
		name := windows.UTF16PtrToString(item.name)
		usage, ok := byName[name]
		if !ok {
			return nil
		}
		delete(byName, name)
		rows = append(rows, memoryRow{name, uint64(item.first), usage})
	}
	return rows
}

func (counter memoryCounter) read(filter string) []memoryRow {
	if rows := counter.readPDH(); len(rows) != 0 {
		return rows
	}
	return query[memoryRow](counter.class, filter)
}

func (device *adapter) memoryLimits() (dedicated, shared uint64) {
	var sizes [3]uint64
	if !device.read(3, unsafe.Pointer(&sizes), 24) {
		return 0, 0
	}
	return sizes[0], sizes[2]
}

func (gpu *gpuState) collectClientMemory(fields map[uint32][]lineproto.Field) {
	for _, row := range gpu.clientMemory.read("WHERE Name LIKE '%" + gpu.prefix + "'") {
		pid, suffix, ok := clientID(row.Name, gpu.prefix)
		if ok && suffix == "" {
			fields[pid] = append(fields[pid],
				lineproto.IntField("smem_used_bytes", int64(row.SharedUsage)),
				lineproto.IntField("vram_used_bytes", int64(row.DedicatedUsage)))
		}
	}
}

func (collector *Collector) collectMemory(points *batch, rows []memoryRow) {
	gpu, npu := collector.gpu, collector.npu
	if gpu != nil && gpu.dedicated > 0 {
		points.add("gpu_memory", gpuTags, lineproto.IntField("vram_total_bytes", int64(gpu.dedicated)))
	}
	if gpu != nil && gpu.shared > 0 {
		points.add("gpu_memory", gpuTags, lineproto.IntField("smem_total_bytes", int64(gpu.shared)))
	}
	for _, row := range rows {
		if gpu != nil && strings.EqualFold(row.Name, gpu.prefix) {
			if gpu.dedicated > 0 {
				points.add("gpu_memory", gpuTags, lineproto.IntField("vram_used_bytes", int64(row.DedicatedUsage)))
			}
			points.add("gpu_memory", gpuTags, lineproto.IntField("smem_used_bytes", int64(row.SharedUsage)))
		}
		if npu != nil && strings.EqualFold(row.Name, npu.prefix) {
			points.add("npu", nil, lineproto.IntField("memory_bytes", int64(row.SharedUsage+row.DedicatedUsage)))
		}
	}
}
