package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

func main() {
	stage := flag.String("stage", "", "temporary directory containing the Windows payload")
	version := flag.String("version", "", "MSI version (major.minor.build)")
	flag.Parse()
	if !filepath.IsAbs(*stage) || flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	if err := build(*stage, *version); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func build(dir, version string) error {
	parts := strings.Split(version, ".")
	if len(parts) != 3 {
		return fmt.Errorf("invalid MSI version: %q", version)
	}
	for index, bits := range []int{8, 8, 16} {
		if _, err := strconv.ParseUint(parts[index], 10, bits); err != nil {
			return fmt.Errorf("invalid MSI version: %w", err)
		}
	}
	files, err := cabinet(dir)
	if err != nil {
		return err
	}
	path, err := windows.UTF16PtrFromString(filepath.Join(dir, "metrics-manager.msi"))
	if err != nil {
		return err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := writePackage(path, dir, version, files); err != nil {
		return err
	}
	return check(verifyPackage, uintptr(unsafe.Pointer(path)))
}

func writePackage(path *uint16, dir, version string, files [][]string) error {
	productCode, err := windows.GenerateGUID()
	if err != nil {
		return err
	}
	packageCode, err := windows.GenerateGUID()
	if err != nil {
		return err
	}
	var handle uint32
	const createDatabase = 3
	if err := check(openDatabase, uintptr(unsafe.Pointer(path)), createDatabase, uintptr(unsafe.Pointer(&handle))); err != nil {
		return err
	}
	db := uintptr(handle)
	defer closeHandle.Call(db)
	if err := summary(db, strings.ToUpper(packageCode.String())); err != nil {
		return fmt.Errorf("package summary: %w", err)
	}
	schema := tables(version, strings.ToUpper(productCode.String()), files)
	validation, err := validationTable(schema)
	if err != nil {
		return err
	}
	for _, data := range append(schema, validation) {
		if err := data.write(db, dir); err != nil {
			return err
		}
	}
	if err := embed(db, "INSERT INTO `_Streams` (`Name`, `Data`) VALUES ('payload.cab', ?)", filepath.Join(dir, "payload.cab")); err != nil {
		return fmt.Errorf("cabinet: %w", err)
	}
	if err := embed(db, "INSERT INTO `Binary` (`Name`, `Data`) VALUES ('MaintenanceClient', ?)", filepath.Join(dir, "mm-tui.exe")); err != nil {
		return fmt.Errorf("maintenance client: %w", err)
	}
	return check(commit, db)
}

func cabinet(dir string) ([][]string, error) {
	var directives strings.Builder
	directives.WriteString(`.Set Cabinet=on
.Set Compress=on
.Set CompressionType=LZX
.Set CompressionMemory=21
.Set CabinetNameTemplate=payload.cab
.Set DiskDirectoryTemplate=.
.Set MaxDiskSize=0
.Set MaxCabinetSize=0
`)
	var files [][]string
	for _, item := range payload {
		_, name, found := strings.Cut(item.filename, "|")
		if !found {
			name = item.filename
		}
		stat, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		if !stat.Mode().IsRegular() || stat.Size() > 1<<31-1 {
			return nil, fmt.Errorf("invalid MSI payload: %s", name)
		}
		fmt.Fprintf(&directives, "%s %s\n", name, item.id)
		files = append(files, []string{item.id, item.component, item.filename, strconv.FormatInt(stat.Size(), 10), "", "", "512", strconv.Itoa(len(files) + 1)})
	}
	if err := os.WriteFile(filepath.Join(dir, "payload.ddf"), []byte(directives.String()), 0600); err != nil {
		return nil, err
	}
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(filepath.Join(system, "makecab.exe"), "/F", "payload.ddf")
	cmd.Dir = dir
	if output, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("makecab: %w: %s", err, output)
	}
	return files, nil
}
