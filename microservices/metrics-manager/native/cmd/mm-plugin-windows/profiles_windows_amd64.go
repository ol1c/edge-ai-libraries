package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"github.com/pelletier/go-toml/v2"
	"golang.org/x/sys/windows"
)

const profileOutput = `[agent]
  interval = "1s"
  flush_interval = "1s"
  quiet = true
[[outputs.file]]
  files = ["stdout"]
  data_format = "influx"
`

func profileConfig(name string, data []byte) ([]byte, error) {
	switch name {
	case "netstat", "swap", "internal", "win_perf_counters":
	default:
		return nil, fmt.Errorf("unsupported or reserved input %q", name)
	}
	var config map[string]any
	if err := toml.Unmarshal(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf}), &config); err != nil {
		return nil, err
	}
	inputs, _ := config["inputs"].(map[string]any)
	instances, _ := inputs[name].([]any)
	if len(config) != 1 || len(inputs) != 1 || len(instances) != 1 {
		return nil, fmt.Errorf("expected only one [[inputs.%s]]", name)
	}
	settings, ok := instances[0].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("expected input table")
	}
	for _, key := range []string{"name_override", "name_prefix", "name_suffix", "tags", "alias"} {
		if _, exists := settings[key]; exists {
			return nil, fmt.Errorf("reserved option %s", key)
		}
	}
	settings["name_prefix"] = "profile_" + name + "_"
	body, err := toml.Marshal(config)
	if err != nil {
		return nil, err
	}
	if bytes.ContainsAny(body, "$@") {
		return nil, fmt.Errorf("environment and secret references are disabled")
	}
	return append([]byte(profileOutput), body...), nil
}

type profileWorker struct {
	role    string
	cmd     *exec.Cmd
	path    string
	started time.Time
	done    chan struct{}
	cancel  chan struct{}
}

func (worker *profileWorker) stop() {
	if worker == nil {
		return
	}
	close(worker.cancel)
	_ = worker.cmd.Process.Kill()
	<-worker.done
	fmt.Fprintf(os.Stderr, "I! %s: stopped (PID %d)\n", worker.role, worker.cmd.Process.Pid)
	_ = os.Remove(worker.path)
}

type profileEvent struct {
	name   string
	worker *profileWorker
	line   string
	err    error
}

type profile struct {
	digest          [32]byte
	active, pending *profileWorker
}

type manager struct {
	options         optionsFile
	devices         deviceInputs
	dir, executable string
	profiles        map[string]*profile
	events          chan profileEvent
	job             windows.Handle
}

func (mgr *manager) start(name string, config []byte) (*profileWorker, error) {
	file, err := os.CreateTemp("", "mm-profile-*.conf")
	if err != nil {
		return nil, err
	}
	path := file.Name()
	_, err = file.Write(config)
	closeErr := file.Close()
	if err == nil {
		err = closeErr
	}
	cmd := exec.Command(mgr.executable, "--config", path, "--quiet")
	cmd.Stderr = os.Stderr
	if err != nil {
		os.Remove(path)
		return nil, err
	}
	reader, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		_ = os.Remove(path)
		return nil, err
	}
	handle, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err == nil {
		err = windows.AssignProcessToJobObject(mgr.job, handle)
		windows.CloseHandle(handle)
	}
	if err != nil {
		reader.Close()
		cmd.Process.Kill()
		cmd.Wait()
		os.Remove(path)
		return nil, err
	}
	role := "metrics-manager-telegraf-" + strings.ReplaceAll(name, "_", "-")
	worker := &profileWorker{role: role, cmd: cmd, path: path, started: time.Now(), done: make(chan struct{}), cancel: make(chan struct{})}
	go func() {
		defer close(worker.done)
		defer cmd.Wait()
		send := func(event profileEvent) bool {
			select {
			case mgr.events <- event:
				return true
			case <-worker.cancel:
				return false
			}
		}
		scanner := bufio.NewScanner(reader)
		scanner.Buffer(nil, 1<<20)
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "profile_"+name+"_") || (name == deviceProfile && deviceLine(line)) {
				if !send(profileEvent{name: name, worker: worker, line: line}) {
					return
				}
			}
		}
		send(profileEvent{name: name, worker: worker, err: scanner.Err()})
	}()
	return worker, nil
}

func (mgr *manager) refresh() {
	entries, err := os.ReadDir(mgr.dir)
	if err != nil && !os.IsNotExist(err) {
		log.Print(err)
		return
	}
	seen := map[string]bool{}
	if mgr.options.path != "" {
		if config := mgr.devices.config(mgr.options.read()); len(config) != 0 {
			seen[deviceProfile] = true
			mgr.update(deviceProfile, config)
		}
	}
	for _, entry := range entries {
		file := entry.Name()
		if !strings.HasSuffix(file, ".conf") || !entry.Type().IsRegular() {
			continue
		}
		name := strings.TrimSuffix(file, ".conf")
		if name == deviceProfile {
			continue
		}
		seen[name] = true
		path := filepath.Join(mgr.dir, file)
		info, err := entry.Info()
		if err != nil || info.Size() > 65536 {
			log.Printf("%s: unreadable or larger than 64 KiB", file)
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			log.Print(err)
			continue
		}
		mgr.update(name, data)
	}
	for name, state := range mgr.profiles {
		if !seen[name] {
			state.pending.stop()
			state.active.stop()
			delete(mgr.profiles, name)
		}
	}
}

func (mgr *manager) update(name string, data []byte) {
	state := mgr.profiles[name]
	if state == nil {
		state = &profile{}
		mgr.profiles[name] = state
	}
	if state.pending != nil && time.Since(state.pending.started) > 15*time.Second {
		log.Printf("%s: no data within 15s, rejecting update", name)
		state.pending.stop()
		state.pending = nil
	}
	digest := sha256.Sum256(data)
	if digest == state.digest {
		return
	}
	state.digest = digest
	state.pending.stop()
	state.pending = nil
	var err error
	if name == deviceProfile {
		state.active.stop()
		state.active = nil
	} else {
		data, err = profileConfig(name, data)
	}
	if err == nil {
		state.pending, err = mgr.start(name, data)
	}
	if err != nil {
		log.Printf("%s: rejected update: %v", name, err)
	}
}

func (mgr *manager) process(event profileEvent, output io.Writer) error {
	state := mgr.profiles[event.name]
	if state == nil || event.worker != state.pending && event.worker != state.active {
		return nil
	}
	if event.line == "" {
		if event.err != nil {
			log.Printf("%s: %v", event.name, event.err)
		}
		log.Printf("%s: Telegraf stopped (PID %d); check configuration and re-enable", event.worker.role, event.worker.cmd.Process.Pid)
		event.worker.stop()
		if event.worker == state.pending {
			state.pending = nil
		} else {
			state.active = nil
		}
		return nil
	}
	if event.worker == state.pending {
		state.active.stop()
		state.active, state.pending = state.pending, nil
		os.Remove(state.active.path)
		fmt.Fprintf(os.Stderr, "I! %s: enabled (PID %d)\n", state.active.role, state.active.cmd.Process.Pid)
	}
	_, err := fmt.Fprintln(output, event.line)
	return err
}

func runProfiles(input io.Reader, output io.Writer, dir, executable string) error {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(job)
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		return err
	}
	mgr := manager{dir: dir, executable: executable, job: job, profiles: map[string]*profile{}, events: make(chan profileEvent)}
	mgr.options.path = filepath.Join(filepath.Dir(dir), "metrics-options.conf")
	defer func() {
		for _, state := range mgr.profiles {
			state.pending.stop()
			state.active.stop()
		}
	}()
	ticks := make(chan struct{}, 1)
	go func() {
		defer close(ticks)
		scanner := bufio.NewScanner(input)
		for scanner.Scan() {
			select {
			case ticks <- struct{}{}:
			default:
			}
		}
	}()
	for {
		select {
		case _, ok := <-ticks:
			if !ok {
				return nil
			}
			if settings := activeSettings(filepath.Dir(dir)); settings != "" {
				mgr.dir = filepath.Join(settings, "telegraf.d")
				mgr.options.path = filepath.Join(settings, "metrics-options.conf")
				mgr.refresh()
			}
		case event := <-mgr.events:
			if err := mgr.process(event, output); err != nil {
				return err
			}
		}
	}
}
