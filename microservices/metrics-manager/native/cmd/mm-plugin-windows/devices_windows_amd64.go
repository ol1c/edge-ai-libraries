package main

import (
	"log"
	"sort"
	"strings"
	"time"

	"github.com/open-edge-platform/edge-ai-libraries/microservices/metrics-manager/native/internal/winmetrics"
	"github.com/pelletier/go-toml/v2"
	"github.com/yusufpapurcu/wmi"
)

const deviceProfile = "network-storage"

const storageInputs = `[[inputs.disk]]
  fieldinclude = ["total", "free", "used", "used_percent"]
[[inputs.diskio]]
  skip_serial_number = true
  tagexclude = ["serial", "wwid"]
  fieldinclude = ["read_bytes", "write_bytes", "reads", "writes"]
`

type adapter struct {
	Name                       string
	HardwareInterface, Virtual bool
}

type deviceInputs struct {
	adapters []adapter
	refresh  time.Time
}

func deviceLine(line string) bool {
	name, _, _ := strings.Cut(line, ",")
	return name == "net" || name == "disk" || name == "diskio"
}

func (devices *deviceInputs) config(options winmetrics.Options) []byte {
	var config strings.Builder
	if options.Storage {
		config.WriteString(storageInputs)
	}
	if options.Network || options.NetworkVirtual {
		if time.Now().After(devices.refresh) {
			var rows []adapter
			err := wmi.QueryNamespace(wmi.CreateQuery(&rows, "", "MSFT_NetAdapter"), &rows, `root\StandardCimv2`)
			if err != nil {
				log.Printf("MSFT_NetAdapter: %v", err)
			} else {
				devices.adapters = rows
			}
			devices.refresh = time.Now().Add(30 * time.Second)
		}
		var names []string
		for _, row := range devices.adapters {
			if row.Name == "" || strings.ContainsAny(row.Name, "*?[]\\$@\r\n") {
				continue
			}
			if (options.Network && row.HardwareInterface && !row.Virtual) || (options.NetworkVirtual && row.Virtual) {
				names = append(names, row.Name)
			}
		}
		if len(names) > 0 {
			sort.Strings(names)
			filters, err := toml.Marshal(map[string][]string{"interfaces": names})
			if err != nil {
				log.Print(err)
				return nil
			}
			config.WriteString(`[[inputs.net]]
  fieldinclude = ["bytes_recv", "bytes_sent", "packets_recv", "packets_sent", "err_in", "err_out", "drop_in", "drop_out", "speed"]
`)
			config.Write(filters)
		}
	} else {
		devices.refresh = time.Time{}
	}
	if config.Len() == 0 {
		return nil
	}
	return []byte(profileOutput + config.String())
}
