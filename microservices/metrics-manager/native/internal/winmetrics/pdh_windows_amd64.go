package winmetrics

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	pdhDLL      = windows.NewLazySystemDLL("pdh.dll")
	pdhOpen     = pdhDLL.NewProc("PdhOpenQueryW")
	pdhAdd      = pdhDLL.NewProc("PdhAddEnglishCounterW")
	pdhCollect  = pdhDLL.NewProc("PdhCollectQueryData")
	pdhRawArray = pdhDLL.NewProc("PdhGetRawCounterArrayW")
	pdhClose    = pdhDLL.NewProc("PdhCloseQuery")
)

type pdhQuery struct {
	handle   uintptr
	counters []pdhCounter
}

type pdhCounter struct {
	handle uintptr
	buffer []byte
}

type rawCounterItem struct {
	name          *uint16
	status        uint32
	stamp         windows.Filetime
	first, second int64
	multi         uint32
}

func openPDH(paths ...string) *pdhQuery {
	query := &pdhQuery{counters: make([]pdhCounter, len(paths))}
	if !success(pdhOpen, 0, 0, uintptr(unsafe.Pointer(&query.handle))) {
		return nil
	}
	for index, name := range paths {
		path, err := windows.UTF16PtrFromString(name)
		if err != nil || !success(pdhAdd, query.handle, uintptr(unsafe.Pointer(path)), 0, uintptr(unsafe.Pointer(&query.counters[index].handle))) {
			query.close()
			return nil
		}
	}
	return query
}

func (query *pdhQuery) close() {
	if query != nil && query.handle != 0 {
		pdhClose.Call(query.handle)
		query.handle = 0
	}
}

func (query *pdhQuery) collect() bool {
	return query != nil && query.handle != 0 && success(pdhCollect, query.handle)
}

func (counter *pdhCounter) read() []rawCounterItem {
	const moreData = 0x800007d2
	var count uint32
	for attempt := 0; attempt < 3; attempt++ {
		size := uint32(len(counter.buffer))
		result, _, _ := pdhRawArray.Call(counter.handle, uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&count)), uintptr(unsafe.Pointer(unsafe.SliceData(counter.buffer))))
		if uint32(result) == moreData && size > uint32(len(counter.buffer)) && size <= 64<<20 {
			counter.buffer = make([]byte, size+size/4)
			continue
		}
		if result != 0 || count == 0 || uintptr(count)*unsafe.Sizeof(rawCounterItem{}) > uintptr(len(counter.buffer)) {
			return nil
		}
		return unsafe.Slice((*rawCounterItem)(unsafe.Pointer(&counter.buffer[0])), count)
	}
	return nil
}

func (item rawCounterItem) valid() bool {
	return item.status <= 1 && item.name != nil && item.first >= 0
}

type engineCounter struct{ *pdhQuery }

func openEngineCounter() *engineCounter {
	return &engineCounter{openPDH(`\GPU Engine(*)\Running Time`)}
}

func (counter *engineCounter) read() []engineRow {
	if counter == nil || !counter.collect() {
		return nil
	}
	items := counter.counters[0].read()
	rows := make([]engineRow, 0, len(items))
	for _, item := range items {
		if item.valid() {
			stamp := uint64(item.stamp.HighDateTime)<<32 | uint64(item.stamp.LowDateTime)
			rows = append(rows, engineRow{windows.UTF16PtrToString(item.name), uint64(item.first), stamp})
		}
	}
	return rows
}
