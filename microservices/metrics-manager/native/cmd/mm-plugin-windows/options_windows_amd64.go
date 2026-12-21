package main

import (
	"bytes"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/open-edge-platform/edge-ai-libraries/microservices/metrics-manager/native/internal/winmetrics"
)

type optionsFile struct {
	path    string
	last    []byte
	current winmetrics.Options
}

func parseOptions(data []byte, previous winmetrics.Options) (winmetrics.Options, error) {
	next := previous
	keys := map[string]*bool{
		"ENABLE_RAPL":            &next.RAPL,
		"ENABLE_POWERSTAT_EXTRA": &next.PowerstatExtra,
		"ENABLE_TURBOSTAT":       &next.Turbostat,
		"ENABLE_TEMPERATURE":     &next.Temperature,
		"ENABLE_INTERRUPTS":      &next.Interrupts,
		"ENABLE_NETWORK":         &next.Network,
		"ENABLE_NETWORK_VIRTUAL": &next.NetworkVirtual,
		"ENABLE_STORAGE":         &next.Storage,
	}
	for index, line := range strings.Split(strings.TrimPrefix(string(data), "\ufeff"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, found := strings.Cut(line, "=")
		option := keys[name]
		if !found || option == nil {
			return previous, fmt.Errorf("line %d: unknown or duplicate option %q", index+1, name)
		}
		delete(keys, name)
		switch value {
		case "true", "false":
			*option = value == "true"
		case "auto":
		default:
			return previous, fmt.Errorf("line %d: expected true, false or auto for %s", index+1, name)
		}
	}
	return next, nil
}

func (file *optionsFile) read() winmetrics.Options {
	data, err := os.ReadFile(file.path)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Print(err)
		}
		return file.current
	}
	if !bytes.Equal(data, file.last) {
		file.last = data
		next, err := parseOptions(data, file.current)
		if err != nil {
			log.Printf("%s: %v; keeping previous options", file.path, err)
		} else {
			file.current = next
		}
	}
	return file.current
}
