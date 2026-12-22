package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/yusufpapurcu/wmi"
	"golang.org/x/sys/windows"
)

type localProcess struct {
	pid    uint32
	handle windows.Handle
}

func ownedProcess(pid uint32, path string) (*localProcess, error) {
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, pid)
	if err != nil {
		return nil, err
	}
	keep := false
	defer func() {
		if !keep {
			windows.CloseHandle(handle)
		}
	}()
	buffer := make([]uint16, 32768)
	size := uint32(len(buffer))
	if err := windows.QueryFullProcessImageName(handle, 0, &buffer[0], &size); err != nil {
		return nil, err
	}
	var token windows.Token
	if err := windows.OpenProcessToken(handle, windows.TOKEN_QUERY, &token); err != nil {
		return nil, err
	}
	defer token.Close()
	owner, err := token.GetTokenUser()
	if err != nil {
		return nil, err
	}
	current, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(windows.UTF16ToString(buffer[:size]), path) || !current.User.Sid.Equals(owner.User.Sid) {
		return nil, fmt.Errorf("unexpected path or owner for PID %d", pid)
	}
	keep = true
	return &localProcess{pid, handle}, nil
}

func (app installation) findCollector() (*localProcess, error) {
	var rows []struct {
		ProcessId                   uint32
		ExecutablePath, CommandLine *string
	}
	if err := wmi.Query("SELECT ProcessId, ExecutablePath, CommandLine FROM Win32_Process WHERE Name='telegraf.exe'", &rows); err != nil {
		return nil, err
	}
	path := filepath.Join(app.runtime, "telegraf.exe")
	config := filepath.Join(app.runtime, "telegraf-windows.conf")
	for _, row := range rows {
		if row.ExecutablePath == nil || !strings.EqualFold(*row.ExecutablePath, path) || row.CommandLine == nil {
			continue
		}
		args, err := windows.DecomposeCommandLine(*row.CommandLine)
		if err == nil && len(args) == 3 && args[1] == "--config" && strings.EqualFold(args[2], config) {
			return ownedProcess(row.ProcessId, path)
		}
	}
	return nil, nil
}

func (process *localProcess) verifyListener() error {
	var rows []struct{ OwningProcess uint32 }
	if err := wmi.QueryNamespace("SELECT OwningProcess FROM MSFT_NetTCPConnection WHERE LocalPort=9273 AND State=2 AND LocalAddress='127.0.0.1'", &rows, `root\StandardCimv2`); err != nil {
		return err
	}
	if len(rows) != 1 || rows[0].OwningProcess != process.pid {
		return fmt.Errorf("port 9273 is not owned by collector PID %d", process.pid)
	}
	return nil
}

func (process *localProcess) wait() error {
	result, err := windows.WaitForSingleObject(process.handle, 5000)
	if err != nil {
		return err
	}
	if result != windows.WAIT_OBJECT_0 {
		return fmt.Errorf("timed out waiting for PID %d", process.pid)
	}
	return nil
}

func (app installation) stop(collector *localProcess) error {
	var rows []struct{ ProcessId uint32 }
	query := fmt.Sprintf("SELECT ProcessId FROM Win32_Process WHERE ParentProcessId=%d AND Name='mm-plugin-windows.exe'", collector.pid)
	if err := wmi.Query(query, &rows); err != nil {
		return err
	}
	var children []*localProcess
	for _, row := range rows {
		child, err := ownedProcess(row.ProcessId, filepath.Join(app.runtime, "mm-plugin-windows.exe"))
		if err == nil {
			defer windows.CloseHandle(child.handle)
			children = append(children, child)
		}
	}
	if err := windows.TerminateProcess(collector.handle, 0); err != nil {
		return err
	}
	if err := collector.wait(); err != nil {
		return err
	}
	for _, child := range children {
		if err := child.wait(); err != nil {
			return err
		}
	}
	fmt.Printf("Stopped collector PID %d.\n", collector.pid)
	return nil
}

func (app installation) closeDashboards() error {
	var rows []struct {
		ProcessId      uint32
		ExecutablePath *string
	}
	if err := wmi.Query("SELECT ProcessId, ExecutablePath FROM Win32_Process WHERE Name='mm-tui.exe'", &rows); err != nil {
		return err
	}
	path := filepath.Join(app.root, "bin", "mm-tui.exe")
	for _, row := range rows {
		if row.ProcessId == uint32(os.Getpid()) || row.ExecutablePath == nil || !strings.EqualFold(*row.ExecutablePath, path) {
			continue
		}
		process, err := ownedProcess(row.ProcessId, path)
		if err != nil {
			return err
		}
		defer windows.CloseHandle(process.handle)
		if err := windows.TerminateProcess(process.handle, 0); err != nil {
			return err
		}
		if err := process.wait(); err != nil {
			return err
		}
	}
	return nil
}
