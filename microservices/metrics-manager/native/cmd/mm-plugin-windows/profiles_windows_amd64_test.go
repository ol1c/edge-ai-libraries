package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/open-edge-platform/edge-ai-libraries/microservices/metrics-manager/native/internal/winmetrics"
	"github.com/pelletier/go-toml/v2"
	"golang.org/x/sys/windows"
)

func TestOptions(t *testing.T) {
	var defaults winmetrics.Options
	previous, err := parseOptions([]byte("\ufeff# test\r\nENABLE_NETWORK=true\r\nENABLE_RAPL=true\nENABLE_STORAGE=true"), defaults)
	if err != nil || previous != (winmetrics.Options{Network: true, RAPL: true, Storage: true}) {
		t.Fatal(previous, err)
	}
	next, err := parseOptions([]byte("ENABLE_RAPL=auto\nENABLE_NETWORK=false\nENABLE_NETWORK_VIRTUAL=true"), previous)
	if err != nil || next != (winmetrics.Options{RAPL: true, NetworkVirtual: true, Storage: true}) {
		t.Fatal(next, err)
	}
	for _, invalid := range []string{"ENABLE_RAPL=true", "ENABLE_GPU=false", "ENABLE_CPU=false", "ENABLE_NPU=false", "ENABLE_STORAGE=1", "ENABLE_NETWORK=TRUE"} {
		got, err := parseOptions([]byte("ENABLE_RAPL=false\n"+invalid), previous)
		if err == nil || got != previous {
			t.Fatal(invalid, got, err)
		}
	}
}

func TestOptionCombinations(t *testing.T) {
	devices := deviceInputs{adapters: []adapter{{Name: "Physical LAN", HardwareInterface: true}, {Name: "Virtual LAN", Virtual: true}, {Name: "Unknown LAN"}}}
	for mask := range 256 {
		var config strings.Builder
		for bit, name := range []string{"RAPL", "POWERSTAT_EXTRA", "TURBOSTAT", "TEMPERATURE", "INTERRUPTS", "NETWORK", "NETWORK_VIRTUAL", "STORAGE"} {
			fmt.Fprintf(&config, "ENABLE_%s=%t\n", name, mask&(1<<bit) != 0)
		}
		options, err := parseOptions([]byte(config.String()), winmetrics.Options{})
		if err != nil || options.RAPL != (mask&1 != 0) || options.PowerstatExtra != (mask&2 != 0) || options.Turbostat != (mask&4 != 0) || options.Temperature != (mask&8 != 0) || options.Interrupts != (mask&16 != 0) {
			t.Fatalf("mask %d: %+v %v", mask, options, err)
		}
		devices.refresh = time.Now().Add(time.Minute)
		data := devices.config(options)
		var parsed map[string]any
		if err := toml.Unmarshal(data, &parsed); err != nil {
			t.Fatal(err)
		}
		for field, want := range map[string]bool{"Physical LAN": mask&32 != 0, "Virtual LAN": mask&64 != 0, "Unknown LAN": false, "[[inputs.disk]]": mask&128 != 0, "[[inputs.diskio]]": mask&128 != 0, "[[inputs.net]]": mask&96 != 0, "[[outputs.file]]": mask&224 != 0} {
			if strings.Contains(string(data), field) != want {
				t.Fatalf("mask %d: %s: %s", mask, field, data)
			}
		}
	}
	devices.adapters = nil
	if len(devices.config(winmetrics.Options{NetworkVirtual: true})) != 0 {
		t.Fatal("empty allowlist enabled net")
	}
}

func TestProfileLifecycle(t *testing.T) {
	executable := os.Getenv("MM_TEST_TELEGRAF")
	if executable == "" {
		t.Skip("set MM_TEST_TELEGRAF to the Windows Telegraf executable")
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(job)
	mgr := manager{dir: t.TempDir(), executable: executable, job: job, profiles: map[string]*profile{}, events: make(chan profileEvent)}
	defer func() {
		for _, state := range mgr.profiles {
			state.active.stop()
			state.pending.stop()
		}
	}()
	path := filepath.Join(mgr.dir, "internal.conf")
	apply := func(options string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("[[inputs.internal]]\n"+options), 0600); err != nil {
			t.Fatal(err)
		}
		mgr.refresh()
	}
	next := func(worker *profileWorker, wantData bool) {
		t.Helper()
		if worker == nil {
			t.Fatal("missing worker")
		}
		deadline := time.After(12 * time.Second)
		for {
			select {
			case event := <-mgr.events:
				if err := mgr.process(event, io.Discard); err != nil {
					t.Fatal(err)
				}
				if event.worker == worker {
					if (event.line != "") != wantData {
						t.Fatalf("unexpected event: %+v", event)
					}
					return
				}
			case <-deadline:
				t.Fatal("no Telegraf event")
			}
		}
	}
	apply("")
	state := mgr.profiles["internal"]
	next(state.pending, true)
	original := state.active
	apply("invalid_setting = true")
	next(state.pending, false)
	if state.active != original || state.pending != nil {
		t.Fatal("failed update replaced working input")
	}
	next(original, true)
	apply("collect_memstats = false")
	next(state.pending, true)
	if state.active == original || original.cmd.ProcessState == nil {
		t.Fatal("previous worker still running")
	}
	current := state.active
	if err := os.Rename(path, path+".disabled"); err != nil {
		t.Fatal(err)
	}
	mgr.refresh()
	if len(mgr.profiles) != 0 || current.cmd.ProcessState == nil {
		t.Fatal("disabled worker still running")
	}
}

func TestProfileConfig(t *testing.T) {
	valid := "[[inputs.netstat]]\n"
	config, err := profileConfig("netstat", []byte("\ufeff"+valid))
	if err != nil || !strings.Contains(string(config), "profile_netstat_") || !strings.Contains(string(config), "[[outputs.file]]") {
		t.Fatal(string(config), err)
	}
	for _, input := range []string{"", "[[", "[[inputs.swap]]", valid + valid, valid + "[[inputs.exec]]", valid + "[[outputs.file]]", valid + "[agent]", valid + "name_override='cpu'", valid + "interval='${INTERVAL}'"} {
		if _, err := profileConfig("netstat", []byte(input)); err == nil {
			t.Errorf("accepted %q", input)
		}
	}
	for _, name := range []string{"cpu", "mem", "disk", "net", "diskio", "execd", "exec"} {
		if _, err := profileConfig(name, []byte("[[inputs."+name+"]]")); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}
