package winmetrics

import (
	"sync"
	"time"

	"github.com/open-edge-platform/edge-ai-libraries/microservices/metrics-manager/native/internal/lineproto"
)

type temperatureWindow struct {
	last              [7]byte
	latest, low, high byte
	sum, count        int
}

func (window *temperatureWindow) add(values [7]byte) {
	var hottest byte
	for _, value := range values {
		if value < 127 {
			hottest = max(hottest, value)
		}
	}
	if hottest == 0 {
		return
	}
	window.last, window.latest = values, hottest
	if window.count == 0 || hottest < window.low {
		window.low = hottest
	}
	window.high = max(window.high, hottest)
	window.sum += int(hottest)
	window.count++
}

type thermalSampler struct {
	mu           sync.Mutex
	window       temperatureWindow
	cancel, done chan struct{}
}

func (sampler *thermalSampler) run(sensor *pmt) {
	defer close(sampler.done)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-sampler.cancel:
			return
		case <-ticker.C:
			values := sensor.coreTemperatures()
			sampler.mu.Lock()
			sampler.window.add(values)
			sampler.mu.Unlock()
		}
	}
}

func (sampler *thermalSampler) stop() {
	close(sampler.cancel)
	<-sampler.done
}

func (collector *Collector) collectThermal(points *batch) {
	var window temperatureWindow
	if collector.thermal != nil && !collector.Options.Temperature {
		collector.thermal.stop()
		collector.thermal = nil
	}
	if collector.thermal != nil {
		sampler := collector.thermal
		sampler.mu.Lock()
		window, sampler.window = sampler.window, temperatureWindow{}
		sampler.mu.Unlock()
		if window.count > 0 {
			points.add("cpu_core_highres", nil, lineproto.IntField("sample_c", int64(window.latest)), lineproto.IntField("min_c", int64(window.low)), lineproto.IntField("max_c", int64(window.high)), number("mean_c", float64(window.sum)/float64(window.count)))
		}
	} else if collector.Options.Temperature {
		collector.thermal = &thermalSampler{cancel: make(chan struct{}), done: make(chan struct{})}
		go collector.thermal.run(collector.sensor)
	}
	if window.count == 0 {
		window.add(collector.sensor.coreTemperatures())
	}
	if window.count == 0 {
		return
	}
	points.add("cpu_core_temperature", nil, lineproto.IntField("max_c", int64(window.latest)))
	if collector.Options.PowerstatExtra {
		for index, value := range window.last {
			if value > 0 && value < 127 {
				label := [...]string{"16:1", "16:3", "16:5", "16:7", "17:1", "17:3", "17:5"}[index]
				points.add("cpu_pmt", []lineproto.Tag{tag("container_byte", label)}, lineproto.IntField("temperature_celsius", int64(value)))
			}
		}
	}
}
