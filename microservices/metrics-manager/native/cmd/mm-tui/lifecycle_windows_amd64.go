package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/open-edge-platform/edge-ai-libraries/microservices/metrics-manager/native/internal/tui"
	"golang.org/x/sys/windows"
)

var maintenance = flag.String("msi-action", "", "Windows Installer maintenance action")

func init() {
	prepareLocal = prepareWindows
}

func localCommand(flags *flag.FlagSet, options *tui.StartupOptions) (bool, error) {
	if options.Uninstall || options.KeepSetup || options.WhatIf {
		valid := options.Uninstall && flags.NArg() == 0
		flags.Visit(func(option *flag.Flag) {
			switch option.Name {
			case "uninstall", "keep-setup", "what-if":
			default:
				valid = false
			}
		})
		if !valid {
			return false, errors.New("use -uninstall only with optional -keep-setup and -what-if")
		}
		return true, nil
	}
	if flags.NArg() != 0 || (options.Start || options.Stop || options.Reload) && flags.NFlag() != 1 {
		return false, fmt.Errorf("unexpected arguments; use -start, -stop or -reload alone")
	}
	if options.Interval <= 0 || options.Width <= 0 {
		return false, fmt.Errorf("interval and width must be positive")
	}
	return !options.Version && options.Endpoint == flags.Lookup("endpoint").DefValue, nil
}

type installation struct {
	root, config, runtime, logs string
}

func installedAt(root string) installation {
	return installation{root, filepath.Join(root, "config"), filepath.Join(root, "runtime"), filepath.Join(root, "logs")}
}

func prepareWindows(options *tui.StartupOptions) (bool, error) {
	local, err := localCommand(flag.CommandLine, options)
	if err != nil || !local {
		return false, err
	}
	self, err := os.Executable()
	if err != nil {
		return false, err
	}
	bin := filepath.Dir(self)
	if !strings.EqualFold(filepath.Base(bin), "bin") {
		if *maintenance == "prepare" && flag.NFlag() == 1 {
			localAppData, err := os.UserCacheDir()
			if err != nil {
				return true, err
			}
			return true, installedAt(filepath.Join(localAppData, "MetricsManager")).maintain(*maintenance, options)
		}
		if options.Start || options.Stop || options.Reload || options.Uninstall {
			return false, errors.New("collector control requires the Windows MSI installation")
		}
		return false, nil
	}
	app := installedAt(filepath.Dir(bin))
	if options.Uninstall {
		return true, app.uninstall(options)
	}
	if *maintenance != "" {
		if flag.NFlag() != 1 {
			return true, errors.New("unexpected installer arguments")
		}
		return true, app.maintain(*maintenance, options)
	}
	return options.Start || options.Stop || options.Reload, app.manage(options)
}

func (app installation) uninstall(options *tui.StartupOptions) error {
	script := filepath.Join(app.runtime, "uninstall-windows.ps1")
	if _, err := os.Stat(script); err != nil {
		return err
	}
	powershell := filepath.Join(os.Getenv("SystemRoot"), `System32\WindowsPowerShell\v1.0\powershell.exe`)
	args := []string{"-NoProfile", "-File", script}
	if options.KeepSetup {
		args = append(args, "-KeepSetup")
	}
	if options.WhatIf {
		args = append(args, "-WhatIf")
		cmd := exec.Command(powershell, args...)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		return cmd.Run()
	}
	name, err := windows.UTF16PtrFromString(fmt.Sprintf(`Local\MetricsManager-Uninstall-%d`, os.Getpid()))
	if err != nil {
		return err
	}
	ready, err := windows.CreateEvent(nil, 0, 0, name)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(ready)
	cmd := exec.Command(powershell, append(args, "-WaitForClient", fmt.Sprint(os.Getpid()))...)
	cmd.Dir = os.TempDir()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	child, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(cmd.Process.Pid))
	if err != nil {
		return cmd.Wait()
	}
	defer windows.CloseHandle(child)
	status, err := windows.WaitForMultipleObjects([]windows.Handle{ready, child}, false, windows.INFINITE)
	if err != nil {
		return err
	}
	if status != windows.WAIT_OBJECT_0 {
		return cmd.Wait()
	}
	return cmd.Process.Release()
}

func (app installation) maintain(action string, options *tui.StartupOptions) error {
	marker := filepath.Join(app.logs, "resume")
	status := filepath.Join(app.logs, "startup-error.txt")
	switch action {
	case "prepare", "remove":
		options.Stop = true
	case "resume":
		if _, err := os.Stat(marker); errors.Is(err, os.ErrNotExist) {
			return nil
		}
		fallthrough
	case "install":
		options.Start = true
	default:
		return fmt.Errorf("unknown installer action %q", action)
	}
	err := app.manage(options)
	if options.Start && err != nil {
		_ = os.WriteFile(status, []byte(err.Error()+"\nRetry with mm-tui -start.\n"), 0600)
	} else if err == nil {
		_ = os.Remove(status)
	}
	return err
}

func (app installation) manage(options *tui.StartupOptions) error {
	if err := os.MkdirAll(app.logs, 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(app.logs, "collector.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := windows.LockFileEx(windows.Handle(lock.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, &windows.Overlapped{}); err != nil {
		return err
	}
	collector, err := app.findCollector()
	if err != nil {
		return err
	}
	if collector != nil {
		defer windows.CloseHandle(collector.handle)
	}
	if options.Stop {
		marker := filepath.Join(app.logs, "resume")
		if *maintenance != "" {
			if err := app.closeDashboards(); err != nil {
				return err
			}
		}
		if *maintenance == "prepare" && collector != nil {
			if err := os.WriteFile(marker, nil, 0600); err != nil {
				return err
			}
		} else if err := os.Remove(marker); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if collector == nil {
			fmt.Println("Collector is already stopped.")
			return nil
		}
		return app.stop(collector)
	}
	plugin := filepath.Join(app.runtime, "mm-plugin-windows.exe")
	active := filepath.Join(app.root, "active")
	if options.Reload {
		if err := publishSettings(app.config, active, plugin); err != nil {
			return err
		}
		if collector == nil {
			fmt.Println("Collector settings saved for the next start.")
		} else {
			fmt.Println("Collector settings published for the next collection cycle.")
		}
		return nil
	}
	if collector == nil {
		if err := app.initializeSettings(active, plugin, *maintenance != ""); err != nil {
			return err
		}
	}
	logPath := filepath.Join(app.logs, "telegraf.log")
	if collector == nil {
		listener, err := net.Listen("tcp4", "127.0.0.1:9273")
		if err != nil {
			return fmt.Errorf("port 9273 is in use or unavailable; check for a running prototype: %w", err)
		}
		listener.Close()
		logFile, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		defer logFile.Close()
		cmd := exec.Command(filepath.Join(app.runtime, "telegraf.exe"), "--config", filepath.Join(app.runtime, "telegraf-windows.conf"))
		cmd.Dir = app.runtime
		cmd.Env = append(os.Environ(), "MM_WINDOWS_PLUGIN="+plugin, "MM_WINDOWS_CONFIG="+active)
		cmd.Stdout, cmd.Stderr = logFile, logFile
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP}
		if err := cmd.Start(); err != nil {
			return err
		}
		defer cmd.Process.Release()
		handle, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
		if err != nil {
			_ = cmd.Process.Kill()
			return err
		}
		defer windows.CloseHandle(handle)
		collector = &localProcess{uint32(cmd.Process.Pid), handle}
		if err := collector.ready(options.Endpoint); err != nil {
			_ = app.stop(collector)
			return fmt.Errorf("%w; see %s", err, logPath)
		}
	} else if err := collector.ready(options.Endpoint); err != nil {
		return fmt.Errorf("%w; see %s", err, logPath)
	}
	_ = os.Remove(filepath.Join(app.logs, "resume"))
	_ = os.Remove(filepath.Join(app.logs, "startup-error.txt"))
	if options.Start {
		fmt.Printf("Ready: %s (PID %d)\nConfiguration: %s\nLog: %s\n", options.Endpoint, collector.pid, app.config, logPath)
	}
	return nil
}

func (process *localProcess) ready(endpoint string) error {
	client := http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	cpu := regexp.MustCompile(`(?m)^cpu_usage_idle[{ ]`)
	memory := regexp.MustCompile(`(?m)^mem_total[{ ]`)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		response, err := client.Get(endpoint)
		if err == nil {
			body, readErr := io.ReadAll(io.LimitReader(response.Body, 16<<20))
			response.Body.Close()
			if response.StatusCode == http.StatusOK && readErr == nil && cpu.Match(body) && memory.Match(body) {
				return process.verifyListener()
			}
		}
		if result, err := windows.WaitForSingleObject(process.handle, 250); err != nil || result != uint32(windows.WAIT_TIMEOUT) {
			return fmt.Errorf("collector PID %d exited before readiness", process.pid)
		}
	}
	return fmt.Errorf("no CPU and memory samples at %s", endpoint)
}
