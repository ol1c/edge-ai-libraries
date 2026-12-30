package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	msi           = windows.NewLazySystemDLL("msi.dll")
	openDatabase  = msi.NewProc("MsiOpenDatabaseW")
	verifyPackage = msi.NewProc("MsiVerifyPackageW")
	closeHandle   = msi.NewProc("MsiCloseHandle")
	importTable   = msi.NewProc("MsiDatabaseImportW")
	commit        = msi.NewProc("MsiDatabaseCommit")
	openView      = msi.NewProc("MsiDatabaseOpenViewW")
	executeView   = msi.NewProc("MsiViewExecute")
	createRecord  = msi.NewProc("MsiCreateRecord")
	setStream     = msi.NewProc("MsiRecordSetStreamW")
	getSummary    = msi.NewProc("MsiGetSummaryInformationW")
	setProperty   = msi.NewProc("MsiSummaryInfoSetPropertyW")
	persist       = msi.NewProc("MsiSummaryInfoPersist")
)

//go:uintptrescapes
func check(proc *windows.LazyProc, args ...uintptr) error {
	status, _, _ := proc.Call(args...)
	if status != 0 {
		return fmt.Errorf("%s: %w", proc.Name, syscall.Errno(status))
	}
	return nil
}

type table struct {
	name, columns, types, keys string
	rows                       [][]string
}

func (data table) write(db uintptr, dir string) error {
	var text strings.Builder
	columns := strings.Fields(data.columns)
	for _, header := range []string{data.columns, data.types, data.name + " " + data.keys} {
		text.WriteString(strings.Join(strings.Fields(header), "\t") + "\r\n")
	}
	for _, row := range data.rows {
		if len(row) != len(columns) {
			return fmt.Errorf("%s: expected %d fields, got %d", data.name, len(columns), len(row))
		}
		text.WriteString(strings.Join(row, "\t") + "\r\n")
	}
	name := data.name + ".idt"
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text.String()), 0600); err != nil {
		return err
	}
	folder, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	file, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	if err := check(importTable, db, uintptr(unsafe.Pointer(folder)), uintptr(unsafe.Pointer(file))); err != nil {
		return fmt.Errorf("%s: %w", data.name, err)
	}
	return nil
}

func viewFor(db uintptr, query string) (uintptr, error) {
	sql, err := windows.UTF16PtrFromString(query)
	if err != nil {
		return 0, err
	}
	var view uint32
	if err := check(openView, db, uintptr(unsafe.Pointer(sql)), uintptr(unsafe.Pointer(&view))); err != nil {
		return 0, err
	}
	return uintptr(view), nil
}

func embed(db uintptr, query, path string) error {
	file, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	view, err := viewFor(db, query)
	if err != nil {
		return err
	}
	defer closeHandle.Call(view)
	record, _, _ := createRecord.Call(1)
	if record == 0 {
		return fmt.Errorf("cannot allocate MSI record")
	}
	defer closeHandle.Call(record)
	if err := check(setStream, record, 1, uintptr(unsafe.Pointer(file))); err != nil {
		return err
	}
	return check(executeView, view, record)
}

func summary(db uintptr, code string) error {
	var handle uint32
	if err := check(getSummary, db, 0, 10, uintptr(unsafe.Pointer(&handle))); err != nil {
		return err
	}
	info := uintptr(handle)
	defer closeHandle.Call(info)
	const (
		vtI4              = 3
		vtLPSTR           = 30
		compressed        = 2
		limitedPrivileges = 8
	)
	for id, value := range map[uintptr]string{2: "Installation Database", 3: productName, 4: manufacturer, 7: "x64;1033", 9: code, 18: "Metrics Manager MSI Builder"} {
		text, err := windows.UTF16PtrFromString(value)
		if err != nil {
			return err
		}
		if err := check(setProperty, info, id, vtLPSTR, 0, 0, uintptr(unsafe.Pointer(text))); err != nil {
			return err
		}
	}
	for id, value := range map[uintptr]uintptr{14: 500, 15: compressed | limitedPrivileges, 19: 2} {
		if err := check(setProperty, info, id, vtI4, value, 0, 0); err != nil {
			return err
		}
	}
	return check(persist, info)
}
