package winmetrics

import (
	"fmt"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var gdi = windows.NewLazySystemDLL("gdi32.dll")
var nodeStats = gdi.NewProc("D3DKMTQueryStatistics")

type adapterInfo struct{ handle, low, high, sources, preferred uint32 }
type adapter struct {
	adapterInfo
	address  pciAddress
	prefix   string
	set      windows.DevInfo
	info     *windows.DevInfoData
	start    time.Time
	previous map[uint32]activity
}

func openAdapter(class, id string) *adapter {
	guid, err := windows.GUIDFromString(class)
	if err != nil {
		return nil
	}
	set, err := windows.SetupDiGetClassDevsEx(&guid, "PCI", 0, windows.DIGCF_PRESENT, 0, "")
	if err != nil {
		return nil
	}
	device := &adapter{set: set, start: time.Now(), previous: make(map[uint32]activity)}
	for index := 0; ; index++ {
		info, err := set.EnumDeviceInfo(index)
		if err != nil {
			break
		}
		instance, _ := set.DeviceInstanceID(info)
		if !strings.HasPrefix(strings.ToUpper(instance), `PCI\VEN_8086&DEV_`+id+"&") {
			continue
		}
		if device.info != nil {
			set.Close()
			return nil
		}
		device.info = info
	}
	if device.info == nil {
		set.Close()
		return nil
	}
	busRaw, _ := set.DeviceRegistryProperty(device.info, windows.SPDRP_BUSNUMBER)
	addressRaw, _ := set.DeviceRegistryProperty(device.info, windows.SPDRP_ADDRESS)
	bus, okBus := busRaw.(uint32)
	address, okAddr := addressRaw.(uint32)
	device.address = pciAddress{bus, address >> 16, address & 0xffff}
	if !okBus || !okAddr || !device.match() {
		set.Close()
		return nil
	}
	device.prefix = fmt.Sprintf("luid_0x%08X_0x%08X_phys_0", device.high, device.low)
	return device
}

func (device *adapter) match() bool {
	request := struct {
		filter  uint64
		count   uint32
		entries *adapterInfo
	}{filter: 1}
	enum := gdi.NewProc("D3DKMTEnumAdapters3")
	if !success(enum, uintptr(unsafe.Pointer(&request))) || request.count == 0 || request.count > 4096 {
		return false
	}
	entries := make([]adapterInfo, request.count)
	request.entries = &entries[0]
	if !success(enum, uintptr(unsafe.Pointer(&request))) {
		return false
	}
	for _, entry := range entries {
		if entry.handle == 0 {
			continue
		}
		var address pciAddress
		if device.handle == 0 && entry.read(6, unsafe.Pointer(&address), 12) && address == device.address {
			device.adapterInfo = entry
		} else {
			entry.close()
		}
	}
	return device.handle != 0
}

func (entry adapterInfo) close() {
	success(gdi.NewProc("D3DKMTCloseAdapter"), uintptr(unsafe.Pointer(&entry.handle)))
}
func (device *adapter) close() {
	if device != nil {
		device.adapterInfo.close()
		device.set.Close()
	}
}

func (entry adapterInfo) read(kind uint32, data unsafe.Pointer, size uint32) bool {
	request := struct {
		handle, kind uint32
		data         unsafe.Pointer
		size         uint32
	}{entry.handle, kind, data, size}
	return success(gdi.NewProc("D3DKMTQueryAdapterInfo"), uintptr(unsafe.Pointer(&request)))
}

func (device *adapter) nodeUsage(node uint32) (float64, bool) {
	request := struct {
		kind, low, high uint32
		_               [12]byte
		running         uint64
		_               [0x300]byte
		node            uint32
	}{kind: 5, low: device.low, high: device.high, node: node}
	if !success(nodeStats, uintptr(unsafe.Pointer(&request))) {
		delete(device.previous, node)
		return 0, false
	}
	now := activity{request.running, uint64(time.Since(device.start) / 100)}
	last, exists := device.previous[node]
	device.previous[node] = now
	if !exists {
		return 0, false
	}
	return now.percent(last)
}
