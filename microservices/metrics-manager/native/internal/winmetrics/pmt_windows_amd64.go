package winmetrics

import (
	"encoding/binary"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

type pmt struct {
	file                     windows.Handle
	region                   uint32
	last                     time.Time
	packageEnergy, npuEnergy uint64
	transfers                uint32
}

func (sensor *pmt) read(code uint32, request []uint32, output []byte) bool {
	var size uint32
	err := windows.DeviceIoControl(sensor.file, code, (*byte)(unsafe.Pointer(unsafe.SliceData(request))), uint32(4*len(request)), &output[0], uint32(len(output)), &size, nil)
	return err == nil && int(size) == len(output)
}

func openPMT() *pmt {
	guid, _ := windows.GUIDFromString("{3dfb2563-5c44-4c59-8d80-baea7d06e6b8}")
	paths, err := windows.CM_Get_Device_Interface_List("", &guid, 0)
	if err != nil || len(paths) != 1 {
		return nil
	}
	path, err := windows.UTF16PtrFromString(paths[0])
	if err != nil {
		return nil
	}
	file, err := windows.CreateFile(path, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return nil
	}
	sensor := &pmt{file: file}
	if !sensor.discover() {
		windows.CloseHandle(file)
		return nil
	}
	return sensor
}

func (sensor *pmt) discover() bool {
	var header [4]byte
	if !sensor.read(0x99984000, nil, header[:]) {
		return false
	}
	size := binary.LittleEndian.Uint32(header[:])
	if size < 24 || size > 16384 {
		return false
	}
	data := make([]byte, size)
	if !sensor.read(0x99984004, nil, data) || binary.LittleEndian.Uint32(data) != 0 {
		return false
	}
	count := binary.LittleEndian.Uint32(data[4:])
	if count > (size-8)/16 {
		return false
	}
	for index := range count {
		entry := data[8+16*index:]
		if binary.LittleEndian.Uint32(entry) == 0 && binary.LittleEndian.Uint32(entry[8:]) == 0x03086000 && binary.LittleEndian.Uint32(entry[12:]) == 838 {
			sensor.region = binary.LittleEndian.Uint32(entry[4:])
			return true
		}
	}
	return false
}

func (sensor *pmt) container(index uint32) ([8]byte, bool) {
	var data [8]byte
	ok := sensor.read(0x9998400c, []uint32{0, sensor.region, index, 1}, data[:])
	return data, ok
}

func (sensor *pmt) collect(points *batch, gpu, npu bool) {
	sensor.collectCoreTemperature(points)
	if temps, valid := sensor.container(15); valid {
		if gpu {
			collectGPUTemperature(points, temps)
		}
		if npu {
			collectNPUTemperature(points, temps)
		}
	}
	if npu {
		sensor.collectTileConfig(points)
	}
	pkg, okP := sensor.container(203)
	energy, okE := sensor.container(206)
	transfers, okT := sensor.container(387)
	if !okP || (npu && (!okE || !okT)) {
		sensor.last = time.Time{}
		return
	}
	now := time.Now()
	seconds := now.Sub(sensor.last).Seconds()
	pkgTicks, npuTicks, ticks := binary.LittleEndian.Uint64(pkg[:]), binary.LittleEndian.Uint64(energy[:]), binary.LittleEndian.Uint32(transfers[:])
	if !sensor.last.IsZero() && seconds > 0 {
		if pkgTicks >= sensor.packageEnergy {
			watts := float64(pkgTicks-sensor.packageEnergy) / 16384 / seconds
			points.add("powerstat_package", nil, number("current_power_consumption_watts", watts))
			if gpu {
				points.add("gpu_power", append(gpuTags, tag("type", "pkg_cur_power")), number("power_w", watts))
			}
		}
		if npu {
			sensor.collectNPURates(points, npuTicks, ticks, seconds)
		}
	}
	sensor.last, sensor.packageEnergy, sensor.npuEnergy, sensor.transfers = now, pkgTicks, npuTicks, ticks
}
