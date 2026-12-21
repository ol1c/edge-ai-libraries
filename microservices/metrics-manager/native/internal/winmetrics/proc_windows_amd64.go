package winmetrics

import (
	"cmp"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"github.com/open-edge-platform/edge-ai-libraries/microservices/metrics-manager/native/internal/lineproto"
	"golang.org/x/sys/windows"
)

type process struct {
	Name                                                              string
	IDProcess, ThreadCount                                            uint32
	ElapsedTime, Timestamp_Sys100NS, PercentProcessorTime, WorkingSet uint64
}

type processState struct {
	buffer    []byte
	fallback  bool
	processes map[uint32]process
	cpu       map[uint32]float64
	owners    map[uint32][]lineproto.Tag
}

func ownerTags(pid uint32) []lineproto.Tag {
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(handle)
	var token windows.Token
	if windows.OpenProcessToken(handle, windows.TOKEN_QUERY, &token) != nil {
		return nil
	}
	defer token.Close()
	owner, err := token.GetTokenUser()
	if err != nil {
		return nil
	}
	sid := owner.User.Sid
	tags := []lineproto.Tag{tag("uid", sid.String())}
	if name, _, _, err := sid.LookupAccount(""); err == nil && name != "" {
		tags = append(tags, tag("user", name))
	}
	return tags
}

var instanceNumber = regexp.MustCompile(`#\d+$`)

func (state *processState) collect(points *batch) {
	rows := state.snapshot()
	if rows == nil {
		rows = query[process]("Win32_PerfRawData_PerfProc_Process", "")
	}
	state.sample(points, rows)
}

func (state *processState) snapshot() []process {
	if state.fallback {
		return nil
	}
	if len(state.buffer) == 0 {
		state.buffer = make([]byte, 1<<20)
	}
	var used uint32
	for {
		err := windows.NtQuerySystemInformation(windows.SystemProcessInformation, unsafe.Pointer(&state.buffer[0]), uint32(len(state.buffer)), &used)
		if err == nil {
			break
		}
		if err != windows.STATUS_INFO_LENGTH_MISMATCH || used <= uint32(len(state.buffer)) || used > 64<<20 {
			state.fallback = true
			return nil
		}
		state.buffer = make([]byte, used+used/4)
	}
	if used > uint32(len(state.buffer)) {
		return nil
	}
	stamp := uint64(time.Now().UnixNano() / 100)
	rows := make([]process, 0, len(state.processes))
	const header = int(unsafe.Sizeof(windows.SYSTEM_PROCESS_INFORMATION{}))
	for data := state.buffer[:used]; len(data) >= header; {
		entry := (*windows.SYSTEM_PROCESS_INFORMATION)(unsafe.Pointer(&data[0]))
		if entry.UniqueProcessID != 0 && entry.CreateTime > 0 {
			name := entry.ImageName.String()
			if len(name) >= 4 && strings.EqualFold(name[len(name)-4:], ".exe") {
				name = name[:len(name)-4]
			}
			rows = append(rows, process{
				Name: name, IDProcess: uint32(entry.UniqueProcessID), ThreadCount: entry.NumberOfThreads,
				ElapsedTime: uint64(entry.CreateTime), Timestamp_Sys100NS: stamp,
				PercentProcessorTime: uint64(entry.UserTime + entry.KernelTime), WorkingSet: uint64(entry.WorkingSetSize),
			})
		}
		next := int(entry.NextEntryOffset)
		if next == 0 {
			return rows
		}
		if next < header || next > len(data) {
			return nil
		}
		data = data[next:]
	}
	return nil
}

func (state *processState) sample(points *batch, rows []process) {
	type rank struct {
		pid uint32
		cpu float64
		ram uint64
	}
	current := make(map[uint32]process, len(rows))
	state.cpu = make(map[uint32]float64, len(rows))
	previous := state.processes
	var ranks []rank
	now := time.Now()
	for _, row := range rows {
		pid := row.IDProcess
		if pid == 0 || row.ElapsedTime == 0 || row.Timestamp_Sys100NS == 0 {
			continue
		}
		row.Name = instanceNumber.ReplaceAllString(row.Name, "")
		current[pid] = row
		last, exists := previous[pid]
		if !exists || last.ElapsedTime != row.ElapsedTime || row.Timestamp_Sys100NS <= last.Timestamp_Sys100NS || row.PercentProcessorTime < last.PercentProcessorTime {
			continue
		}
		cpu := 100 * float64(row.PercentProcessorTime-last.PercentProcessorTime) / float64(row.Timestamp_Sys100NS-last.Timestamp_Sys100NS)
		state.cpu[pid] = cpu
		ranks = append(ranks, rank{pid, cpu, row.WorkingSet})
	}
	state.processes = current
	owners := make(map[uint32][]lineproto.Tag)
	for _, byRAM := range []bool{false, true} {
		slices.SortFunc(ranks, func(left, right rank) int {
			cpu, ram := cmp.Compare(right.cpu, left.cpu), cmp.Compare(right.ram, left.ram)
			if byRAM {
				cpu, ram = ram, cpu
			}
			return cmp.Or(cpu, ram, cmp.Compare(left.pid, right.pid))
		})
		for _, item := range ranks[:min(20, len(ranks))] {
			if _, seen := owners[item.pid]; seen {
				continue
			}
			owner := state.owners[item.pid]
			if owner == nil {
				owner = ownerTags(item.pid)
			}
			owners[item.pid] = owner
			row := current[item.pid]
			*points = append(*points, lineproto.Point{
				Measurement: "process", Timestamp: now,
				Tags: append([]lineproto.Tag{tag("pid", strconv.Itoa(int(item.pid))), tag("process", row.Name)}, owner...),
				Fields: []lineproto.Field{
					number("cpu_percent", item.cpu),
					lineproto.IntField("memory_rss_bytes", int64(row.WorkingSet)),
					lineproto.IntField("threads", int64(row.ThreadCount)),
				},
			})
		}
	}
	state.owners = owners
}
