package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestBuild(t *testing.T) {
	dir := t.TempDir()
	for _, item := range payload {
		parts := strings.Split(item.filename, "|")
		if err := os.WriteFile(filepath.Join(dir, parts[len(parts)-1]), []byte(item.id), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := build(dir, "255.255.65535"); err != nil {
		t.Fatal(err)
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	path, err := windows.UTF16PtrFromString(filepath.Join(dir, "metrics-manager.msi"))
	if err != nil {
		t.Fatal(err)
	}
	var handle uint32
	if err := check(openDatabase, uintptr(unsafe.Pointer(path)), 0, uintptr(unsafe.Pointer(&handle))); err != nil {
		t.Fatal(err)
	}
	db := uintptr(handle)
	defer closeHandle.Call(db)
	fetch := msi.NewProc("MsiViewFetch")
	checks := map[string]int{
		"SELECT `Property` FROM `Property` WHERE `Property` = 'ALLUSERS'":                                                           0,
		"SELECT `Property` FROM `Property` WHERE `Property` = 'UpgradeCode' AND `Value` = '{63BF7E14-5C50-49F4-B07B-FD0E3CBC914B}'": 1,
		"SELECT `File` FROM `File`":                                      10,
		"SELECT `Component` FROM `Component` WHERE `Attributes` = 260":   4,
		"SELECT `Name` FROM `_Streams` WHERE `Name` = 'payload.cab'":     1,
		"SELECT `Name` FROM `Binary` WHERE `Name` = 'MaintenanceClient'": 1,
		"SELECT `Action` FROM `CustomAction`":                            5,
	}
	for _, data := range tables("255.255.65535", "", nil) {
		types := strings.Fields(data.types)
		for index, column := range strings.Fields(data.columns) {
			nullable := "N"
			if types[index][0] >= 'A' && types[index][0] <= 'Z' {
				nullable = "Y"
			}
			query := fmt.Sprintf("SELECT `Column` FROM `_Validation` WHERE `Table` = '%s' AND `Column` = '%s' AND `Nullable` = '%s'", data.name, column, nullable)
			checks[query] = 1
		}
	}
	for query, want := range checks {
		view, err := viewFor(db, query)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		defer closeHandle.Call(view)
		if err := check(executeView, view, 0); err != nil {
			t.Fatal(err)
		}
		var count int
		for {
			var record uint32
			status, _, _ := fetch.Call(view, uintptr(unsafe.Pointer(&record)))
			if status == uintptr(windows.ERROR_NO_MORE_ITEMS) {
				break
			}
			if status != 0 {
				t.Fatalf("%s: fetch error %d", query, status)
			}
			closeHandle.Call(uintptr(record))
			count++
		}
		if count != want {
			t.Errorf("%s: got %d rows, want %d", query, count, want)
		}
	}
}

func TestInvalidVersion(t *testing.T) {
	for _, version := range []string{"1.2", "1.2.3.4", "256.0.0", "1.256.0", "0.1.65536", "0.1.beta"} {
		if err := build(t.TempDir(), version); err == nil || !strings.Contains(err.Error(), "invalid MSI version") {
			t.Errorf("%s: expected version error, got %v", version, err)
		}
	}
}
