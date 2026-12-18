package winmetrics

import (
	"strings"
	"unsafe"

	"github.com/open-edge-platform/edge-ai-libraries/microservices/metrics-manager/native/internal/lineproto"
)

type memoryRow struct {
	Name                        string
	SharedUsage, DedicatedUsage uint64
}

func (device *adapter) memoryLimits() (dedicated, shared uint64) {
	var sizes [3]uint64
	if !device.read(3, unsafe.Pointer(&sizes), 24) {
		return 0, 0
	}
	return sizes[0], sizes[2]
}

func (gpu *gpuState) collectClientMemory(fields map[uint32][]lineproto.Field) {
	filter := "WHERE Name LIKE '%" + gpu.prefix + "'"
	for _, row := range query[memoryRow](counterPrefix+"GPUProcessMemory", filter) {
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
