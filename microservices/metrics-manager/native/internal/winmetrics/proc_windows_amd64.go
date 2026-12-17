package winmetrics

import (
	"cmp"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/open-edge-platform/edge-ai-libraries/microservices/metrics-manager/native/internal/lineproto"
)

type process struct {
	Name                                                              string
	IDProcess, ThreadCount                                            uint32
	ElapsedTime, Timestamp_Sys100NS, PercentProcessorTime, WorkingSet uint64
}

type processState struct {
	processes map[uint32]process
}

var instanceNumber = regexp.MustCompile(`#\d+$`)

func (state *processState) collect(points *batch) {
	state.sample(points, query[process]("Win32_PerfRawData_PerfProc_Process", ""))
}

func (state *processState) sample(points *batch, rows []process) {
	type rank struct {
		pid uint32
		cpu float64
		ram uint64
	}
	current := make(map[uint32]process, len(rows))
	var ranks []rank
	now := time.Now()
	for _, row := range rows {
		pid := row.IDProcess
		if pid == 0 || row.ElapsedTime == 0 || row.Timestamp_Sys100NS == 0 {
			continue
		}
		row.Name = instanceNumber.ReplaceAllString(row.Name, "")
		current[pid] = row
		last, exists := state.processes[pid]
		if !exists || last.ElapsedTime != row.ElapsedTime || row.Timestamp_Sys100NS <= last.Timestamp_Sys100NS || row.PercentProcessorTime < last.PercentProcessorTime {
			continue
		}
		cpu := 100 * float64(row.PercentProcessorTime-last.PercentProcessorTime) / float64(row.Timestamp_Sys100NS-last.Timestamp_Sys100NS)
		ranks = append(ranks, rank{pid, cpu, row.WorkingSet})
	}
	state.processes = current
	seen := make(map[uint32]bool)
	for _, byRAM := range []bool{false, true} {
		slices.SortFunc(ranks, func(left, right rank) int {
			cpu, ram := cmp.Compare(right.cpu, left.cpu), cmp.Compare(right.ram, left.ram)
			if byRAM {
				cpu, ram = ram, cpu
			}
			return cmp.Or(cpu, ram, cmp.Compare(left.pid, right.pid))
		})
		for _, item := range ranks[:min(20, len(ranks))] {
			if seen[item.pid] {
				continue
			}
			seen[item.pid] = true
			row := current[item.pid]
			*points = append(*points, lineproto.Point{
				Measurement: "process", Timestamp: now,
				Tags: []lineproto.Tag{tag("pid", strconv.Itoa(int(item.pid))), tag("process", row.Name)},
				Fields: []lineproto.Field{
					number("cpu_percent", item.cpu),
					lineproto.IntField("memory_rss_bytes", int64(row.WorkingSet)),
					lineproto.IntField("threads", int64(row.ThreadCount)),
				},
			})
		}
	}
}
