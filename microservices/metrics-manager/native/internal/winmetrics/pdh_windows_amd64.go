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

type engineCounter struct {
	query, counter uintptr
	buffer         []byte
}

type rawCounterItem struct {
	name          *uint16
	status        uint32
	stamp         windows.Filetime
	first, second int64
	multi         uint32
}

func openEngineCounter() *engineCounter {
	var counter engineCounter
	if !success(pdhOpen, 0, 0, uintptr(unsafe.Pointer(&counter.query))) {
		return nil
	}
	path, _ := windows.UTF16PtrFromString(`\GPU Engine(*)\Running Time`)
	if !success(pdhAdd, counter.query, uintptr(unsafe.Pointer(path)), 0, uintptr(unsafe.Pointer(&counter.counter))) {
		counter.close()
		return nil
	}
	return &counter
}

func (counter *engineCounter) close() {
	if counter != nil {
		pdhClose.Call(counter.query)
	}
}

func (counter *engineCounter) read() []engineRow {
	if counter == nil || !success(pdhCollect, counter.query) {
		return nil
	}
	const moreData = 0x800007d2
	var count uint32
	for attempt := 0; attempt < 3; attempt++ {
		size := uint32(len(counter.buffer))
		result, _, _ := pdhRawArray.Call(counter.counter, uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&count)), uintptr(unsafe.Pointer(unsafe.SliceData(counter.buffer))))
		if uint32(result) == moreData && size > uint32(len(counter.buffer)) && size <= 64<<20 {
			counter.buffer = make([]byte, size+size/4)
			continue
		}
		if result != 0 || count == 0 || uintptr(count)*unsafe.Sizeof(rawCounterItem{}) > uintptr(len(counter.buffer)) {
			return nil
		}
		items := unsafe.Slice((*rawCounterItem)(unsafe.Pointer(&counter.buffer[0])), count)
		rows := make([]engineRow, 0, count)
		for _, item := range items {
			if item.status > 1 || item.name == nil || item.first < 0 {
				continue
			}
			stamp := uint64(item.stamp.HighDateTime)<<32 | uint64(item.stamp.LowDateTime)
			rows = append(rows, engineRow{windows.UTF16PtrToString(item.name), uint64(item.first), stamp})
		}
		return rows
	}
	return nil
}
