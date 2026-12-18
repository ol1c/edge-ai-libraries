package winmetrics

import (
	"encoding/binary"
	"time"

	"github.com/open-edge-platform/edge-ai-libraries/microservices/metrics-manager/native/internal/lineproto"
)

type membwState struct {
	last        time.Time
	read, write uint64
}

func (state *membwState) collect(points *batch, sensor *pmt) {
	write, writeOK := sensor.container(258)
	read, readOK := sensor.container(259)
	if !readOK || !writeOK {
		*state = membwState{}
		return
	}
	state.sample(points, time.Now(), binary.LittleEndian.Uint64(read[:]), binary.LittleEndian.Uint64(write[:]))
}

func (state *membwState) sample(points *batch, now time.Time, read, write uint64) {
	previous := *state
	*state = membwState{last: now, read: read, write: write}
	seconds := now.Sub(previous.last).Seconds()
	if previous.last.IsZero() || seconds <= 0 || read < previous.read || write < previous.write {
		return
	}
	const bytesPerTransfer = 32
	readRate := float64(read-previous.read) * bytesPerTransfer / seconds
	writeRate := float64(write-previous.write) * bytesPerTransfer / seconds
	points.add("memory_bandwidth", nil,
		lineproto.FixedFloatField("read_bytes_per_second", readRate, 0),
		lineproto.FixedFloatField("write_bytes_per_second", writeRate, 0),
		lineproto.FixedFloatField("total_bytes_per_second", readRate+writeRate, 0))
}
